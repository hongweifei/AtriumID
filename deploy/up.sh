#!/usr/bin/env bash
# 一键部署：生成配置、启动数据库、初始化租户与客户端、启动服务。
set -euo pipefail

DIR="$(cd "$(dirname "$0")" && pwd)"
# Stable shared configuration path. compose.yaml mounts this file as env_file,
# deploy/matrix/setup.sh reads the same $DIR/atrium.env, and the one-time
# bootstrap credentials live next to it in $DIR/bootstrap.json.
ENV_FILE="$DIR/atrium.env"
MODE="${1:-core}"
case "$MODE" in
  core|matrix|archive) ;;
  *) echo "用法：$0 [core|matrix|archive]" >&2; exit 1 ;;
esac

if [ ! -f "$ENV_FILE" ]; then
  "$DIR/init.sh"
fi

if [ ! -f "$DIR/secrets/tls/tls.crt" ]; then
  echo "缺少 TLS 证书：请把证书放到 deploy/secrets/tls/tls.crt 与 tls.key，或删除 deploy/atrium.env 后重新初始化" >&2
  exit 1
fi

set -a
# shellcheck disable=SC1091
. "$ENV_FILE"
set +a

# Docker 控制面 sidecar 需要独立的随机令牌，并需要让宿主 Docker 看到的部署
# 路径与容器内一致。解析 compose 前补齐这两个变量，避免 matrix-manager 因空令牌退出。
# 与 envfile.ValidateValue 一致：Compose 与 Bash 只能共同读取不含单引号与行尾
# 反斜杠的值；单引号在 Compose 的单引号值中没有转义，行尾反斜杠会被当作续行。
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
  if [ -n "$reason" ]; then
    printf '错误：拒绝写入含%s的环境变量值\n' "$reason" >&2
    return 1
  fi
  printf "'%s'" "$value"
}

ensure_env_value() {
  local key="$1" value="$2" file="$3" quoted tmp owner reason
  [ -n "$value" ] || return 0
  reason="$(env_value_reason "$value")"
  if [ -n "$reason" ]; then
    printf '错误：拒绝把含%s的值写入 %s\n' "$reason" "$key" >&2
    return 1
  fi
  quoted="$(env_quote "$value")"
  if grep -qxF "$key=$quoted" "$file" 2>/dev/null; then
    export "$key=$value"
    return 0
  fi
  tmp="$(mktemp "$(dirname "$file")/.atrium.env.XXXXXX")"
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
  ' "$file" > "$tmp"
  chmod 600 "$tmp"
  owner="$(stat -c '%u:%g' "$file" 2>/dev/null || true)"
  if [ -n "$owner" ]; then
    chown "$owner" "$tmp" 2>/dev/null || true
  fi
  mv -f "$tmp" "$file"
  export "$key=$value"
}

database_backend() {
  local url="$1" prefix
  case "$url" in
    postgres://*|postgresql://*) printf 'postgres' ;;
    libsql://*) printf 'libsql-remote' ;;
    file://*|file:*) printf 'libsql-local' ;;
    *://*) return 1 ;;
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

DB_URL="${ATRIUM_DATABASE_URL:-}"
[ -n "$DB_URL" ] || { echo "错误：atrium.env 缺少 ATRIUM_DATABASE_URL" >&2; exit 1; }
DB_BACKEND="$(database_backend "$DB_URL")" || {
  echo "错误：不支持的数据库地址协议：$DB_URL" >&2
  echo "仅支持 postgres://、postgresql://、libsql://、file: 或本地文件路径。" >&2
  exit 1
}
case "$DB_BACKEND" in
  libsql-remote)
    REMOTE_HOST="${DB_URL#libsql://}"
    REMOTE_HOST="${REMOTE_HOST%%/*}"
    if [ -z "$REMOTE_HOST" ] || [ "$REMOTE_HOST" = "$DB_URL" ]; then
      echo "错误：libsql:// 地址必须包含主机名：$DB_URL" >&2
      exit 1
    fi
    case "$DB_URL" in
      *\?*)
        echo "错误：libsql:// 地址不能携带查询参数，访问令牌请通过 ATRIUM_DATABASE_AUTH_TOKEN 提供：$DB_URL" >&2
        exit 1
        ;;
    esac
    [ -n "${ATRIUM_DATABASE_AUTH_TOKEN:-}" ] || {
      echo "错误：远程 libsql:// 连接必须设置 ATRIUM_DATABASE_AUTH_TOKEN" >&2
      exit 1
    }
    ;;
  libsql-local)
    LOCAL_PATH="$(local_libsql_path "$DB_URL")"
    case "$LOCAL_PATH" in
      /var/lib/atrium/*) ;;
      *)
        echo "错误：Docker 部署的本地 libSQL 文件必须位于持久化卷 /var/lib/atrium 内（例如 file:/var/lib/atrium/atrium.db）：$DB_URL" >&2
        exit 1
        ;;
    esac
    case "$LOCAL_PATH" in
      *'/../'*|*'/./'*|*/..|*/.)
        echo "错误：本地 libSQL 文件路径不能包含 . 或 .. 段：$DB_URL" >&2
        exit 1
        ;;
    esac
    ;;
esac

# syncsd 与 archiver 通过同一个 atrium.env 读取数据库配置；归档连接必须与主连接一致。
if [ -z "${ATRIUM_ARCHIVER_DATABASE_URL:-}" ]; then
  ensure_env_value ATRIUM_ARCHIVER_DATABASE_URL "$DB_URL" "$ENV_FILE"
elif [ "$ATRIUM_ARCHIVER_DATABASE_URL" != "$DB_URL" ]; then
  echo "错误：ATRIUM_ARCHIVER_DATABASE_URL 必须与 ATRIUM_DATABASE_URL 一致：$ATRIUM_ARCHIVER_DATABASE_URL" >&2
  exit 1
fi
if [ "$DB_BACKEND" = "libsql-remote" ]; then
  if [ -z "${ATRIUM_ARCHIVER_DATABASE_AUTH_TOKEN:-}" ]; then
    ensure_env_value ATRIUM_ARCHIVER_DATABASE_AUTH_TOKEN "$ATRIUM_DATABASE_AUTH_TOKEN" "$ENV_FILE"
  elif [ "$ATRIUM_ARCHIVER_DATABASE_AUTH_TOKEN" != "$ATRIUM_DATABASE_AUTH_TOKEN" ]; then
    echo "错误：ATRIUM_ARCHIVER_DATABASE_AUTH_TOKEN 必须与 ATRIUM_DATABASE_AUTH_TOKEN 一致" >&2
    exit 1
  fi
fi

if [ -z "${ATRIUM_MATRIX_MANAGER_TOKEN:-}" ]; then
  command -v openssl >/dev/null 2>&1 || {
    echo "错误：缺少 openssl，无法生成 ATRIUM_MATRIX_MANAGER_TOKEN" >&2
    exit 1
  }
  ATRIUM_MATRIX_MANAGER_TOKEN="$(openssl rand -base64 32)"
fi
ensure_env_value ATRIUM_MATRIX_MANAGER_TOKEN "$ATRIUM_MATRIX_MANAGER_TOKEN" "$ENV_FILE"
ensure_env_value ATRIUM_MATRIX_DEPLOY_ROOT "$DIR" "$ENV_FILE"

# 显式配置模式把宿主 atrium.env 以 rw 挂载给非 root identityd（compose.env.yaml），
# 管理控制台保存 Matrix/SMTP 镜像值与部署级安装配置时写入这个部署产物。
chmod 600 "$ENV_FILE" 2>/dev/null || true
if command -v chown >/dev/null 2>&1; then
  chown 65532:65532 "$ENV_FILE" 2>/dev/null || true
fi

COMPOSE=(docker compose --env-file "$ENV_FILE" -f "$DIR/compose.yaml")
if [ "$DB_BACKEND" = "postgres" ]; then
  COMPOSE+=(-f "$DIR/compose.postgres.yaml")
fi
COMPOSE+=(-f "$DIR/compose.env.yaml")

PROFILES=()
case "$MODE" in
  matrix) PROFILES=(--profile matrix) ;;
  archive) PROFILES=(--profile matrix --profile archive) ;;
esac

# Matrix 层自动收敛（默认 auto）：
#   0/false/no/off  关闭
#   1/true/yes/on   强制：缺少控制脚本、非 root 或 apply 失败都视为部署失败
#   auto（默认）    仅当 control.sh 存在且以 root 运行时执行；否则给出警告与手动命令
provision_matrix() {
  local control="$DIR/matrix/control.sh"
  local gate="${ATRIUM_PROVISION_MATRIX:-auto}"
  local forced=0
  case "$gate" in
    0|false|no|off)
      echo "已跳过 Matrix 自动收敛（ATRIUM_PROVISION_MATRIX=$gate）。"
      return 0
      ;;
    1|true|yes|on) forced=1 ;;
  esac
  if [ ! -f "$control" ]; then
    if [ "$forced" -eq 1 ]; then
      echo "错误：ATRIUM_PROVISION_MATRIX=$gate，但缺少 $control。" >&2
      echo "请把完整 deploy/matrix 目录复制到宿主机后重试，或设置 ATRIUM_PROVISION_MATRIX=0 跳过。" >&2
      return 1
    fi
    echo "警告：未找到 $control，Matrix 层未自动收敛。" >&2
    echo "需要 Matrix 时把完整 deploy/matrix 目录复制到宿主机，然后执行：sudo bash $control apply" >&2
    return 0
  fi
  if [ "$(id -u)" -ne 0 ]; then
    if [ "$forced" -eq 1 ]; then
      echo "错误：Matrix 收敛需要 root（MAS 数据目录必须归属 UID 65532）：sudo bash $control apply" >&2
      return 1
    fi
    echo "警告：Matrix 收敛需要 root，本次未执行。手动执行：sudo bash $control apply" >&2
    return 0
  fi
  local seconds="${ATRIUM_PROVISION_MATRIX_TIMEOUT:-900}"
  case "$seconds" in
    ''|*[!0-9]*) echo "错误：ATRIUM_PROVISION_MATRIX_TIMEOUT 必须是正整数秒。" >&2; return 1 ;;
  esac
  local -a limiter=()
  if command -v timeout >/dev/null 2>&1; then
    limiter=(timeout --foreground --kill-after=30 "$seconds")
  else
    echo "警告：缺少 timeout（coreutils），Matrix 收敛没有时间上限。" >&2
  fi
  echo "收敛 Matrix 层：$control apply（最多 ${seconds}s）"
  local status=0
  set +e
  "${limiter[@]}" bash "$control" apply
  status=$?
  set -e
  if [ "$status" -ne 0 ]; then
    echo "错误：Matrix 收敛失败（退出码 $status）。" >&2
    echo "修正后手动执行：sudo bash $control apply" >&2
    return 1
  fi
  echo "Matrix 层已收敛。"
  return 0
}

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
  if [ "$DB_BACKEND" = "postgres" ]; then
    echo "  ${COMPOSE[*]} up -d --wait postgres"
  else
    echo "  已配置 libSQL（${DB_BACKEND}），跳过内置 PostgreSQL 服务"
  fi
  echo "  ${COMPOSE[*]} run --rm ${BOOTSTRAP[*]} identityd /usr/local/bin/identityd bootstrap"
  echo "  ${COMPOSE[*]} ${PROFILES[*]} up -d"
  if [ "$MODE" != "core" ] && [ -f "$DIR/matrix/control.sh" ]; then
    echo "  sudo bash $DIR/matrix/control.sh apply（ATRIUM_PROVISION_MATRIX=${ATRIUM_PROVISION_MATRIX:-auto}）"
  elif [ "$MODE" != "core" ]; then
    echo "  警告：缺少 $DIR/matrix/control.sh，Matrix 层不会自动收敛"
  fi
  exit 0
fi

if [ "$DB_BACKEND" = "postgres" ]; then
  echo "启动数据库…"
  "${COMPOSE[@]}" up -d --wait postgres
else
  echo "使用已配置的 libSQL 数据库（${DB_BACKEND}），跳过内置 PostgreSQL…"
fi

echo "初始化租户与管理员…"
if [ -f "$DIR/bootstrap.json" ]; then
  mv "$DIR/bootstrap.json" "$DIR/bootstrap.$(date -u +%Y%m%dT%H%M%SZ).json"
fi
"${COMPOSE[@]}" run --rm "${BOOTSTRAP[@]}" identityd /usr/local/bin/identityd bootstrap \
  > "$DIR/bootstrap.json"
chmod 600 "$DIR/bootstrap.json"

echo "启动服务…"
"${COMPOSE[@]}" "${PROFILES[@]}" up -d

PROVISION_STATUS=0
if [ "$MODE" != "core" ]; then
  provision_matrix || PROVISION_STATUS=$?
fi

SUMMARY="部署完成。"
if [ "$PROVISION_STATUS" -ne 0 ]; then
  SUMMARY="基础部署已启动，但 Matrix 层收敛失败；请按上方命令修正后重试。"
fi

cat <<INFO

${SUMMARY}

签发者：${ATRIUM_ISSUER}
管理控制台：${ATRIUM_ISSUER}/console/
管理员与客户端凭据：deploy/bootstrap.json（只在此处保存，请立即转存）

下一步：
  $MODE 模式下若启用了 Matrix，请把 deploy/matrix/appservice.yaml 注册到 Synapse 并填写令牌后重启。
  Matrix 配置与 compose 使用同一份稳定文件：$ENV_FILE（deploy/matrix/setup.sh 也读取它）。
  在管理控制台保存安装配置后，Docker 不会自动重启同步/归档容器；请执行：
    docker compose --env-file "$ENV_FILE" -f "$DIR/compose.yaml" \
      --profile matrix --profile archive up -d --force-recreate syncsd archiver
  归档检索：curl -H "Authorization: Bearer $(grep '^ATRIUM_ARCHIVER_API_TOKEN=' "$ENV_FILE" | cut -d'"' -f2)" \\
    "${ATRIUM_ISSUER}/archive/search" 由 archiver 提供，直连 127.0.0.1:8082。

INFO

exit "$PROVISION_STATUS"
