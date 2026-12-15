#!/usr/bin/env bash
# 容器首次安装：生成数据库口令、安装令牌与临时 TLS 证书，启动数据库和账号服务器。
set -euo pipefail

DIR="$(cd "$(dirname "$0")" && pwd)"
ENV_FILE="$DIR/.env"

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

# 原子写入/替换一个 KEY=VALUE；用于给旧 .env 与导出的 atrium.env 补齐
# Matrix 控制面 sidecar 所需变量，避免 --profile matrix 时令牌为空。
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

umask 077
touch "$ENV_FILE"

# 读取现有 .env 中的键值，不执行文件内容。
env_file_get() {
  local name="$1" file="$2" line
  [ -r "$file" ] || return 0
  line="$(grep -m1 "^$name=" "$file" 2>/dev/null || true)"
  [ -n "$line" ] || return 0
  line="${line#*=}"
  case "$line" in
    \"*\") line="${line#\"}"; line="${line%\"}" ;;
    \'*\') line="${line#\'}"; line="${line%\'}" ;;
  esac
  printf '%s' "$line"
}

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

if ! grep -q '^ATRIUM_SETUP_TOKEN=' "$ENV_FILE"; then
  echo "ATRIUM_SETUP_TOKEN=$(openssl rand -hex 16)" >> "$ENV_FILE"
fi

FILE_URL="$(env_file_get ATRIUM_DEFAULT_DATABASE_URL "$ENV_FILE")"
PRESET_URL="$FILE_URL"
[ -n "$PRESET_URL" ] || PRESET_URL="${ATRIUM_DEFAULT_DATABASE_URL:-}"
[ -n "$PRESET_URL" ] || PRESET_URL="${ATRIUM_DATABASE_URL:-}"
FILE_TOKEN="$(env_file_get ATRIUM_DATABASE_AUTH_TOKEN "$ENV_FILE")"
PRESET_TOKEN="$FILE_TOKEN"
[ -n "$PRESET_TOKEN" ] || PRESET_TOKEN="${ATRIUM_DATABASE_AUTH_TOKEN:-}"

if [ -z "$PRESET_URL" ]; then
  DB_BACKEND=postgres
else
  DB_BACKEND="$(database_backend "$PRESET_URL")" || {
    echo "错误：不支持的数据库地址协议：$PRESET_URL" >&2
    echo "仅支持 postgres://、postgresql://、libsql://、file: 或本地文件路径。" >&2
    exit 1
  }
fi

case "$DB_BACKEND" in
  postgres)
    if [[ "$PRESET_URL" =~ ^postgres(ql)?://[^:/@]+:([^@/]+)@postgres([:/]|$) ]]; then
      ensure_env_value POSTGRES_PASSWORD "${BASH_REMATCH[2]}" "$ENV_FILE"
    fi
    if ! grep -q '^POSTGRES_PASSWORD=' "$ENV_FILE"; then
      ensure_env_value POSTGRES_PASSWORD "$(openssl rand -hex 24)" "$ENV_FILE"
      echo "已生成数据库口令"
    fi
    PASSWORD="$(env_file_get POSTGRES_PASSWORD "$ENV_FILE")"
    if [ -z "$FILE_URL" ]; then
      if [ -n "$PRESET_URL" ]; then
        ensure_env_value ATRIUM_DEFAULT_DATABASE_URL "$PRESET_URL" "$ENV_FILE"
      else
        ensure_env_value ATRIUM_DEFAULT_DATABASE_URL "postgres://atrium:$PASSWORD@postgres:5432/atrium?sslmode=disable" "$ENV_FILE"
      fi
    fi
    ;;
  libsql-remote)
    REMOTE_HOST="${PRESET_URL#libsql://}"
    REMOTE_HOST="${REMOTE_HOST%%/*}"
    if [ -z "$REMOTE_HOST" ] || [ "$REMOTE_HOST" = "$PRESET_URL" ]; then
      echo "错误：libsql:// 地址必须包含主机名：$PRESET_URL" >&2
      exit 1
    fi
    case "$PRESET_URL" in
      *\?*)
        echo "错误：libsql:// 地址不能携带查询参数，访问令牌请通过 ATRIUM_DATABASE_AUTH_TOKEN 提供：$PRESET_URL" >&2
        exit 1
        ;;
    esac
    [ -n "$PRESET_TOKEN" ] || {
      echo "错误：远程 libsql:// 连接必须设置 ATRIUM_DATABASE_AUTH_TOKEN" >&2
      exit 1
    }
    ensure_env_value ATRIUM_DEFAULT_DATABASE_URL "$PRESET_URL" "$ENV_FILE"
    ensure_env_value ATRIUM_DATABASE_AUTH_TOKEN "$PRESET_TOKEN" "$ENV_FILE"
    ;;
  libsql-local)
    validate_docker_local_path "$PRESET_URL"
    ensure_env_value ATRIUM_DEFAULT_DATABASE_URL "$PRESET_URL" "$ENV_FILE"
    if [ -n "$PRESET_TOKEN" ]; then
      ensure_env_value ATRIUM_DATABASE_AUTH_TOKEN "$PRESET_TOKEN" "$ENV_FILE"
    fi
    ;;
esac
set -a
# shellcheck disable=SC1090
. "$ENV_FILE"
set +a

# 控制面令牌与宿主部署绝对路径必须存在于 compose 插值环境；首次安装从 .env
# 读取，导出 atrium.env 后再次确保，供后续 --profile matrix 使用。
if [ -z "${ATRIUM_MATRIX_MANAGER_TOKEN:-}" ]; then
  ensure_env_value ATRIUM_MATRIX_MANAGER_TOKEN "$(openssl rand -base64 32)" "$ENV_FILE"
fi
ensure_env_value ATRIUM_MATRIX_DEPLOY_ROOT "$DIR" "$ENV_FILE"

ADDRESS="$(hostname -I 2>/dev/null | awk '{print $1}')"
[ -n "$ADDRESS" ] || ADDRESS="127.0.0.1"
# shellcheck disable=SC1091
. "$DIR/setup-tls.sh"
prepare_setup_tls "$ENV_FILE" "$ADDRESS" "$DIR"
set -a
# shellcheck disable=SC1090
. "$ENV_FILE"
set +a

COMPOSE=(docker compose --env-file "$ENV_FILE" -f "$DIR/compose.yaml")
POSTGRES_COMPOSE=()
if [ "$DB_BACKEND" = "postgres" ]; then
  POSTGRES_COMPOSE=(-f "$DIR/compose.postgres.yaml")
  COMPOSE+=("${POSTGRES_COMPOSE[@]}")
fi

# matrix-manager 没有 profile，因此上面的 core compose up 已启动它，并使用
# 本脚本在 .env 中确保过的令牌与部署路径。导出 atrium.env 后只需一次有界
# reconcile；sidecar 在每次 status/enable 前重新读取命名卷中的 env，不需要
# --force-recreate。
reconcile_matrix_manager() {
  local -a limiter=()
  if command -v timeout >/dev/null 2>&1; then
    limiter=(timeout --foreground --kill-after=10 300)
  else
    echo "警告：缺少 timeout（coreutils），matrix-manager 校验没有时间上限。" >&2
  fi
  "${limiter[@]}" "${COMPOSE[@]}" up -d matrix-manager
}

env_file_value() {
  local name="$1" file="$2"
  [ -r "$file" ] || return 0
  (
    set +e
    # shellcheck disable=SC1090
    . "$file" >/dev/null 2>&1
    printf '%s' "${!name:-}"
  )
}

# Matrix 自动开通（默认 auto）：
#   0/false/no/off  关闭
#   1/true/yes/on   强制；缺少控制脚本或 apply 失败返回非零
#   auto（默认）    导出配置后，仅当 atrium.env 有非空 ATRIUM_MATRIX_AS_TOKEN
#                   且存在 deploy/matrix/control.sh 时执行
# 执行前必须已把安装配置导出到 deploy/atrium.env；core 安装没有令牌，不会启动 Matrix。
provision_first_run_matrix() {
  local gate="${ATRIUM_FIRST_RUN_MATRIX:-auto}"
  local control="$DIR/matrix/control.sh"
  local env_file="$DIR/atrium.env"
  local forced=0
  case "$gate" in
    0|false|no|off)
      echo "已跳过 Matrix 自动开通（ATRIUM_FIRST_RUN_MATRIX=$gate）。"
      return 0
      ;;
    1|true|yes|on) forced=1 ;;
  esac
  local as_token
  as_token="$(env_file_value ATRIUM_MATRIX_AS_TOKEN "$env_file")"
  if [ -z "$as_token" ]; then
    if [ "$forced" -eq 1 ]; then
      echo "警告：ATRIUM_FIRST_RUN_MATRIX=$gate，但 atrium.env 没有 ATRIUM_MATRIX_AS_TOKEN；按 core 安装处理，跳过 Matrix。" >&2
    fi
    return 0
  fi
  if [ ! -f "$control" ]; then
    if [ "$forced" -eq 1 ]; then
      echo "错误：ATRIUM_FIRST_RUN_MATRIX=$gate，但缺少 $control。" >&2
      echo "请把完整 deploy/matrix 目录放到 $DIR/matrix 后手动执行：sudo bash $control apply" >&2
      return 1
    fi
    echo "警告：atrium.env 已配置 Matrix，但未找到 $control；Matrix 层未自动开通。" >&2
    echo "需要 Matrix 时把完整 deploy/matrix 目录复制到宿主机，然后执行：sudo bash $control apply" >&2
    return 0
  fi
  if [ "$(id -u)" -ne 0 ]; then
    echo "错误：Matrix 收敛需要 root（MAS 数据目录必须归属 UID 65532）：sudo bash $control apply" >&2
    return 1
  fi
  local seconds="${ATRIUM_FIRST_RUN_MATRIX_TIMEOUT:-900}"
  case "$seconds" in
    ''|*[!0-9]*) echo "错误：ATRIUM_FIRST_RUN_MATRIX_TIMEOUT 必须是正整数秒。" >&2; return 1 ;;
  esac
  if ! command -v timeout >/dev/null 2>&1; then
    echo "错误：缺少 timeout（coreutils），无法有界执行 Matrix 收敛。手动执行：sudo bash $control apply" >&2
    return 1
  fi
  local log_dir="$DIR/matrix/data/.control"
  if ! mkdir -p "$log_dir" 2>/dev/null; then
    log_dir="$DIR"
  fi
  local log="$log_dir/first-run-matrix-apply.log"
  echo "收敛 Matrix 层：$control apply（最多 ${seconds}s，日志：$log）"
  local status=0
  set +e
  timeout --foreground --kill-after=30 "$seconds" bash "$control" apply 2>&1 | tee -a "$log"
  status=${PIPESTATUS[0]}
  set -e
  if [ "$status" -ne 0 ]; then
    echo "错误：Matrix 收敛失败（退出码 $status）；未声明安装成功。" >&2
    echo "修正后手动执行：sudo bash $control apply" >&2
    return 1
  fi
  echo "Matrix 层已收敛。"

  # control.sh 的 enable 会先重跑 setup.sh 再启动 syncsd；apply 已经完成收敛，
  # 这里只复现 enable 的主 compose 启动步骤（幂等），避免第二次完整收敛。
  # 同时启动 matrix-manager，让管理控制台在首次安装后即可远程管理 Matrix。
  local -a main_compose=(docker compose --env-file "$env_file" -f "$DIR/compose.yaml" "${POSTGRES_COMPOSE[@]}")
  echo "启动 syncsd 与 matrix-manager（profile matrix）…"
  if ! "${main_compose[@]}" --profile matrix up -d syncsd matrix-manager; then
    echo "错误：syncsd 或 matrix-manager 启动失败，Matrix 自动开通未完成。" >&2
    echo "手动执行：$(printf '%s ' "${main_compose[@]}")--profile matrix up -d syncsd matrix-manager" >&2
    return 1
  fi
  local deadline=$((SECONDS + 30)) id state
  while [ "$SECONDS" -lt "$deadline" ]; do
    id="$("${main_compose[@]}" --profile matrix ps -q syncsd 2>/dev/null | head -1 || true)"
    if [ -n "$id" ]; then
      state="$(docker inspect --format '{{.State.Status}}' "$id" 2>/dev/null || true)"
      if [ "$state" = running ]; then
        echo "syncsd 已启动。"
        return 0
      fi
    fi
    sleep 1
  done
  echo "错误：syncsd 未在 30 秒内进入 running 状态。" >&2
  echo "手动检查：$(printf '%s ' "${main_compose[@]}")--profile matrix ps syncsd" >&2
  return 1
}

if [ "$DB_BACKEND" = "postgres" ]; then
  "${COMPOSE[@]}" up -d --wait postgres
else
  echo "使用已配置的 libSQL 数据库（${DB_BACKEND}），跳过内置 PostgreSQL…"
fi
"${COMPOSE[@]}" up -d

# 安装向导把配置写入容器数据卷 /var/lib/atrium/atrium.env。deploy/atrium.env
# 是 up.sh、compose.yaml 与 deploy/matrix/setup.sh 共用的稳定路径；只在向导
# 写入成功后复制，绝不预先创建空文件（存在空文件会让 identityd 跳过安装向导）。
EXPORT_WAIT="${ATRIUM_FIRST_RUN_WAIT:-600}"
EXPORTED=0
if [ ! -f "$DIR/atrium.env" ] && [ "$EXPORT_WAIT" -gt 0 ]; then
  echo "等待安装完成并导出 deploy/atrium.env（最多 ${EXPORT_WAIT}s；设置 ATRIUM_FIRST_RUN_WAIT=0 可跳过）…"
  deadline=$((SECONDS + EXPORT_WAIT))
  while [ "$SECONDS" -lt "$deadline" ]; do
    tmp="$(mktemp "$DIR/.atrium.env.XXXXXX")"
    if "${COMPOSE[@]}" cp identityd:/var/lib/atrium/atrium.env "$tmp" >/dev/null 2>&1 && [ -s "$tmp" ]; then
      chmod 600 "$tmp"
      mv -f "$tmp" "$DIR/atrium.env"
      EXPORTED=1
      echo "已导出：$DIR/atrium.env"
      ensure_env_value ATRIUM_MATRIX_MANAGER_TOKEN "${ATRIUM_MATRIX_MANAGER_TOKEN:-}" "$DIR/atrium.env"
      ensure_env_value ATRIUM_MATRIX_DEPLOY_ROOT "$DIR" "$DIR/atrium.env"
      boot="$(mktemp "$DIR/.bootstrap.XXXXXX")"
      if "${COMPOSE[@]}" cp identityd:/var/lib/atrium/bootstrap.json "$boot" >/dev/null 2>&1 && [ -s "$boot" ]; then
        chmod 600 "$boot"
        mv -f "$boot" "$DIR/bootstrap.json"
        echo "已导出：$DIR/bootstrap.json"
      else
        rm -f "$boot"
      fi
      break
    fi
    rm -f "$tmp"
    sleep 5
  done
fi

SCHEME=http
if [ -n "${ATRIUM_SETUP_TLS_CERT_FILE:-}" ] || [ "${ATRIUM_SETUP_TLS_REVERSE_PROXY:-}" = "true" ] || [ "${ATRIUM_SETUP_TLS_REVERSE_PROXY:-}" = "1" ]; then
  SCHEME=https
fi
if [ "$SCHEME" = "http" ]; then
  echo "错误：远程安装需要 TLS 证书，或显式确认由 TLS 反向代理终止。" >&2
  exit 1
fi

CONTROL_STATUS=0
if [ "$EXPORTED" -eq 1 ]; then
  echo "校验 Matrix 控制面 sidecar（matrix-manager）…"
  if ! reconcile_matrix_manager; then
    CONTROL_STATUS=1
    echo "错误：matrix-manager 未能启动；管理控制台的 Matrix 开关不可用。" >&2
    echo "手动执行：$(printf '%s ' "${COMPOSE[@]}")up -d matrix-manager" >&2
  fi
fi

MATRIX_PROVISION_STATUS=0
if [ "$EXPORTED" -eq 1 ]; then
  provision_first_run_matrix || MATRIX_PROVISION_STATUS=$?
fi

SUMMARY="容器已启动。"
if [ "$MATRIX_PROVISION_STATUS" -ne 0 ]; then
  SUMMARY="容器已启动，但 Matrix 自动开通未完成；请按上方命令修正。"
elif [ "$CONTROL_STATUS" -ne 0 ]; then
  SUMMARY="容器已启动，但 Matrix 控制面 sidecar 未就绪；管理控制台无法启用 Matrix。"
fi

EXIT_STATUS="$MATRIX_PROVISION_STATUS"
if [ "$EXIT_STATUS" -eq 0 ] && [ "$CONTROL_STATUS" -ne 0 ]; then
  EXIT_STATUS=1
fi

cat <<INFO

${SUMMARY}

首次安装：$SCHEME://$ADDRESS:8090/?token=$ATRIUM_SETUP_TOKEN
数据库连接串已预填为容器内地址；如安装页未自动带入，请按以下值填写：
INFO
if [ "$DB_BACKEND" = "postgres" ]; then
  printf '  %s\n' "postgres://atrium:$PASSWORD@postgres:5432/atrium?sslmode=disable"
else
  printf '  %s\n' "$PRESET_URL"
  if [ "$DB_BACKEND" = "libsql-remote" ]; then
    printf '  访问令牌：使用 ATRIUM_DATABASE_AUTH_TOKEN 中预置的令牌\n'
  fi
fi
cat <<INFO

安装完成后控制台：https://<站点域名>/console/
配置导出：安装完成后本脚本会把容器内配置复制到 deploy/atrium.env 与 deploy/bootstrap.json。
  Matrix 的 deploy/matrix/setup.sh 与 compose.yaml 使用同一份 deploy/atrium.env。
  若等待超时，稍后手动执行：
  docker compose --env-file deploy/.env -f deploy/compose.yaml cp identityd:/var/lib/atrium/atrium.env deploy/atrium.env
Matrix 自动开通：ATRIUM_FIRST_RUN_MATRIX 默认 auto；导出后有 AS 令牌且存在 deploy/matrix/control.sh 时自动执行
  sudo bash deploy/matrix/control.sh apply 并启动 syncsd 与 matrix-manager。设为 0 可关闭；需要 root 与 Docker Compose 2.24+。
  失败时本次脚本返回非零，可按上方日志中的手动命令重试。
日志：docker compose --env-file deploy/.env -f deploy/compose.yaml logs -f identityd

INFO

exit "$EXIT_STATUS"
