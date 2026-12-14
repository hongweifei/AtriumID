#!/usr/bin/env bash
# Matrix 部署控制面：只读状态、收敛应用、重启与日志。
# 供人直接调用，也供 Go 控制客户端解析（stdout 只输出一个 JSON 对象）。
set -euo pipefail

DIR="$(cd "$(dirname "$0")" && pwd)"
DEPLOY="$(cd "$DIR/.." && pwd)"
ENV_FILE="${ATRIUM_ENV_FILE:-$DEPLOY/atrium.env}"
MATRIX_ENV="$DIR/matrix.env"
RECORD="$DIR/data/.control/last-apply.env"
SERVICES=(matrix-postgres mas synapse client matrix-proxy)
COMPOSE=()
COMPOSE_READY=0

die() { printf '错误：%s\n' "$*" >&2; exit 1; }

usage() {
  cat >&2 <<'USAGE'
用法：
  control.sh status
  control.sh apply
  control.sh enable
  control.sh disable
  control.sh restart <服务...>
  control.sh logs <服务> --tail <行数>

服务：matrix-postgres、mas、synapse、client、matrix-proxy
status/apply/enable/disable 在 stdout 输出单个 JSON 对象；其他命令的错误写入 stderr。
USAGE
}

require_docker() {
  command -v docker >/dev/null 2>&1 || die "未找到 docker 命令：请先安装 Docker 与 Compose"
  command -v sha256sum >/dev/null 2>&1 || die "缺少 sha256sum（coreutils）：无法计算配置哈希"
  docker info >/dev/null 2>&1 || die "Docker 不可用：无法连接 Docker 守护进程（检查 docker 服务与当前用户权限）"
  docker compose version >/dev/null 2>&1 || die "需要 Docker Compose v2 插件（docker compose）"
  local raw parsed major minor
  raw="$(docker compose version --short 2>/dev/null || true)"
  parsed="$(printf '%s' "$raw" | sed -n 's/^[^0-9]*\([0-9][0-9]*\)\.\([0-9][0-9]*\).*/\1 \2/p' | head -1)"
  [ -n "$parsed" ] || die "无法解析 Docker Compose 版本：需要 2.24 或更高"
  major="${parsed%% *}"
  minor="${parsed##* }"
  if [ "$major" -lt 2 ] || { [ "$major" -eq 2 ] && [ "$minor" -lt 24 ]; }; then
    die "Docker Compose 版本为 $raw：需要 2.24 或更高"
  fi
}

build_compose() {
  COMPOSE=(docker compose)
  if [ -f "$MATRIX_ENV" ]; then
    COMPOSE+=(--env-file "$MATRIX_ENV")
    COMPOSE_READY=1
  else
    COMPOSE_READY=0
  fi
  COMPOSE+=(-f "$DIR/compose.yaml")
}

load_env() {
  MATRIX_SERVER=""
  [ -r "$ENV_FILE" ] || return 0
  set -a
  # shellcheck disable=SC1090
  . "$ENV_FILE"
  set +a
  set -euo pipefail
  if [ -z "${ATRIUM_MATRIX_SERVER_NAME:-}" ] && [ -n "${ATRIUM_ISSUER:-}" ]; then
    local issuer domain
    issuer="${ATRIUM_ISSUER%/}"
    domain="${issuer#https://}"
    domain="${domain#http://}"
    domain="${domain%%:*}"
    MATRIX_SERVER="matrix.$domain"
  else
    MATRIX_SERVER="${ATRIUM_MATRIX_SERVER_NAME:-}"
  fi
}

is_configured() {
  [ -r "$ENV_FILE" ] || return 1
  [ -f "$MATRIX_ENV" ] || return 1
  [ -f "$DIR/data/mas/config.yaml" ] || return 1
  [ -f "$DIR/data/mas/atrium.yaml" ] || return 1
  [ -f "$DIR/data/synapse/homeserver.yaml" ] || return 1
  [ -f "$DIR/data/synapse/appservice.yaml" ] || return 1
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

record_value() {
  local key="$1"
  [ -r "$RECORD" ] || return 0
  sed -n "s/^$key=//p" "$RECORD" | head -1
}

container_id() {
  local service="$1"
  [ "$COMPOSE_READY" -eq 1 ] || return 0
  "${COMPOSE[@]}" ps -q "$service" 2>/dev/null | head -1 || true
}

# 输出 state|health；无健康检查时为 none。
service_state() {
  local id="$1" out
  if [ -z "$id" ]; then
    printf 'absent|none'
    return 0
  fi
  out="$(docker inspect --format '{{.State.Status}}|{{if .State.Health}}{{.State.Health.Status}}{{else}}none{{end}}' "$id" 2>/dev/null || true)"
  if [ -n "$out" ]; then
    printf '%s' "$out"
  else
    printf 'unknown|none'
  fi
}

STATE=()
HEALTH=()
collect_services() {
  local svc id pair
  STATE=()
  HEALTH=()
  for svc in "${SERVICES[@]}"; do
    id="$(container_id "$svc")"
    pair="$(service_state "$id")"
    STATE+=("${pair%%|*}")
    HEALTH+=("${pair##*|}")
  done
}

any_running() {
  local state
  for state in "${STATE[@]}"; do
    [ "$state" = running ] && return 0
  done
  return 1
}

all_running() {
  local state
  for state in "${STATE[@]}"; do
    [ "$state" = running ] || return 1
  done
  return 0
}

unhealthy_services() {
  local health
  for health in "${HEALTH[@]}"; do
    case "$health" in
      unhealthy|starting) return 0 ;;
    esac
  done
  return 1
}

probe_failed() {
  command -v curl >/dev/null 2>&1 || return 1
  [ -n "$MATRIX_SERVER" ] || return 1
  curl -fsS --max-time 3 "http://127.0.0.1:8008/health" >/dev/null 2>&1 || return 0
  curl -fsS -k --max-time 3 --resolve "$MATRIX_SERVER:443:127.0.0.1" \
    "https://$MATRIX_SERVER/login" >/dev/null 2>&1 || return 0
  return 1
}

image_version() {
  local service="$1" id ref label
  id="$(container_id "$service")"
  [ -n "$id" ] || return 0
  ref="$(docker inspect --format '{{.Config.Image}}' "$id" 2>/dev/null || true)"
  [ -n "$ref" ] || return 0
  label="$(docker image inspect --format '{{index .Config.Labels "org.opencontainers.image.version"}}' "$ref" 2>/dev/null || true)"
  case "$label" in
    ''|'<no value>'|null) ;;
    *) printf '%s' "$label"; return 0 ;;
  esac
  label="$(docker image inspect --format '{{index .Config.Labels "org.label-schema.version"}}' "$ref" 2>/dev/null || true)"
  case "$label" in
    ''|'<no value>'|null) ;;
    *) printf '%s' "$label" ;;
  esac
}

json_escape() {
  local value="$1"
  value="${value//\\/\\\\}"
  value="${value//\"/\\\"}"
  value="${value//$'\n'/ }"
  value="${value//$'\r'/ }"
  value="${value//$'\t'/ }"
  printf '%s' "$value"
}

json_string() { printf '"%s"' "$(json_escape "$1")"; }

print_health_array() {
  local index
  printf '['
  for index in "${!SERVICES[@]}"; do
    [ "$index" -eq 0 ] || printf ','
    printf '{"name":%s,"state":%s,"health":%s}' \
      "$(json_string "${SERVICES[$index]}")" \
      "$(json_string "${STATE[$index]}")" \
      "$(json_string "${HEALTH[$index]}")"
  done
  printf ']'
}

read_sync_metrics() {
  SYNC_PENDING=0
  SYNC_DEAD_LETTERS=0
  LAST_SYNC_AT=null
  command -v curl >/dev/null 2>&1 || return 0
  local body pending dead last epoch timestamp
  body="$(curl -fsS --max-time 2 "http://127.0.0.1:8081/metrics" 2>/dev/null || true)"
  [ -n "$body" ] || return 0
  pending="$(printf '%s\n' "$body" | awk '$1 == "atrium_sync_backlog" { value = $2 } END { print value }')"
  dead="$(printf '%s\n' "$body" | awk '$1 ~ /^atrium_sync_dead_letters_total(\{|$)/ { total += $NF } END { printf "%.0f", total + 0 }')"
  last="$(printf '%s\n' "$body" | awk '$1 == "atrium_sync_last_success_timestamp_seconds" { value = $2 } END { print value }')"
  case "$pending" in
    ''|*[!0-9]*) ;;
    *) SYNC_PENDING="$pending" ;;
  esac
  case "$dead" in
    ''|*[!0-9]*) ;;
    *) SYNC_DEAD_LETTERS="$dead" ;;
  esac
  [ -n "$last" ] || return 0
  epoch="$(awk -v value="$last" 'BEGIN { printf "%.0f", value + 0 }')"
  [ "$epoch" -gt 0 ] 2>/dev/null || return 0
  timestamp="$(date -u -d "@$epoch" +%Y-%m-%dT%H:%M:%SZ 2>/dev/null || true)"
  if [ -z "$timestamp" ]; then
    timestamp="$(date -u -r "$epoch" +%Y-%m-%dT%H:%M:%SZ 2>/dev/null || true)"
  fi
  [ -n "$timestamp" ] && LAST_SYNC_AT="\"$timestamp\""
}

validate_service() {
  local candidate="$1" service
  case "$candidate" in
    ''|*[!A-Za-z0-9._-]*) die "不安全的服务名：$candidate" ;;
  esac
  for service in "${SERVICES[@]}"; do
    [ "$candidate" = "$service" ] && return 0
  done
  die "未知服务：$candidate（允许：${SERVICES[*]}）"
}

parse_service_csv() {
  local csv="$1" item
  local -a parsed=()
  PARSED_SERVICES=()
  [ -n "$csv" ] || return 0
  IFS=',' read -r -a parsed <<< "$csv"
  for item in "${parsed[@]}"; do
    validate_service "$item"
    PARSED_SERVICES+=("$item")
  done
}

cmd_status() {
  [ "$#" -eq 0 ] || die "status 不接受参数"
  require_docker
  build_compose
  load_env
  collect_services

  local configured=false running=false degraded=false drift=false
  local current_config="" current_desired="" applied_config applied_desired
  local any=false
  if is_configured; then
    configured=true
    current_config="$(config_hash)"
    current_desired="$(desired_hash)"
    applied_config="$(record_value config_hash)"
    applied_desired="$(record_value desired_hash)"
    if [ -z "$applied_config" ] || [ "$applied_config" != "$current_config" ] \
      || [ "$applied_desired" != "$current_desired" ]; then
      drift=true
    fi
  fi
  all_running && running=true
  any_running && any=true
  if [ "$running" = true ]; then
    if [ "$drift" = true ] || unhealthy_services || probe_failed; then
      degraded=true
    fi
  elif [ "$any" = true ]; then
    degraded=true
  fi

  local synapse_version mas_version
  synapse_version="$(image_version synapse)"
  mas_version="$(image_version mas)"
  read_sync_metrics

  printf '{"configured":%s,"running":%s,"degraded":%s,"config_hash":%s,"desired_hash":%s,"drift":%s,"synapse_version":%s,"mas_version":%s,"services":' \
    "$configured" "$running" "$degraded" \
    "$(json_string "$current_config")" "$(json_string "$current_desired")" "$drift" \
    "$(json_string "$synapse_version")" "$(json_string "$mas_version")"
  print_health_array
  printf ',"sync_pending":%d,"sync_dead_letters":%d,"last_sync_at":%s}\n' \
    "$SYNC_PENDING" "$SYNC_DEAD_LETTERS" "$LAST_SYNC_AT"
}

cmd_apply() {
  [ "$#" -eq 0 ] || die "apply 不接受参数"
  require_docker
  [ "$(id -u)" -eq 0 ] || die "apply 需以 root 运行：MAS 数据目录与密钥必须归属 UID 65532"
  [ -x "$DIR/setup.sh" ] || die "缺少可执行的 $DIR/setup.sh"
  build_compose
  [ -f "$MATRIX_ENV" ] || [ -f "$ENV_FILE" ] || die "未找到 atrium.env：请先完成账号服务器部署"
  printf '运行 setup.sh…\n' >&2
  if ! "$DIR/setup.sh" >&2; then
    die "setup.sh 执行失败，Matrix 配置未收敛"
  fi
  [ -r "$RECORD" ] || die "setup.sh 未写入应用记录：$RECORD"
  build_compose

  local changed_csv recreated_csv current_config
  changed_csv="$(record_value changed)"
  recreated_csv="$(record_value recreated)"
  local CHANGED=() RECREATED=()
  parse_service_csv "$changed_csv"
  CHANGED=("${PARSED_SERVICES[@]}")
  parse_service_csv "$recreated_csv"
  RECREATED=("${PARSED_SERVICES[@]}")

  current_config="$(config_hash)"
  collect_services
  printf '{"changed":'
  local index
  printf '['
  for index in "${!CHANGED[@]}"; do
    [ "$index" -eq 0 ] || printf ','
    json_string "${CHANGED[$index]}"
  done
  printf '],"recreated":['
  for index in "${!RECREATED[@]}"; do
    [ "$index" -eq 0 ] || printf ','
    json_string "${RECREATED[$index]}"
  done
  printf '],"config_hash":%s,"health":' "$(json_string "$current_config")"
  print_health_array
  printf '}\n'
}

bounded() {
  local seconds="$1"
  shift
  command -v timeout >/dev/null 2>&1 || die "缺少 timeout（coreutils）：enable/disable 需要有限时操作"
  timeout "$seconds" "$@"
}

print_service_name_array() {
  local index
  local -a names=("$@")
  printf '['
  for index in "${!names[@]}"; do
    [ "$index" -eq 0 ] || printf ','
    json_string "${names[$index]}"
  done
  printf ']'
}

require_main_deploy() {
  [ -f "$DEPLOY/atrium.env" ] || die "缺少 $DEPLOY/atrium.env：请先完成账号服务器部署"
  [ -f "$DEPLOY/compose.yaml" ] || die "缺少 $DEPLOY/compose.yaml"
  [ -f "$DEPLOY/compose.postgres.yaml" ] || die "缺少 $DEPLOY/compose.postgres.yaml"
}

wait_main_service_running() {
  local service="$1" deadline=$((SECONDS + 30)) id state
  while [ "$SECONDS" -lt "$deadline" ]; do
    id="$(docker compose --env-file "$DEPLOY/atrium.env" \
      -f "$DEPLOY/compose.yaml" -f "$DEPLOY/compose.postgres.yaml" \
      --profile matrix ps -q "$service" 2>/dev/null | head -1 || true)"
    if [ -n "$id" ]; then
      state="$(docker inspect --format '{{.State.Status}}' "$id" 2>/dev/null || true)"
      [ "$state" = running ] && return 0
    fi
    sleep 1
  done
  return 1
}

cmd_enable() {
  [ "$#" -eq 0 ] || die "enable 不接受参数"
  require_docker
  require_main_deploy
  [ "$(id -u)" -eq 0 ] || die "enable 需以 root 运行：会执行 setup.sh 并调整 MAS/Synapse 数据目录"
  [ -x "$DIR/setup.sh" ] || die "缺少可执行的 $DIR/setup.sh"
  if [ -n "${ATRIUM_ENV_FILE:-}" ] && [ ! "$ENV_FILE" -ef "$DEPLOY/atrium.env" ]; then
    die "enable 要求 ATRIUM_ENV_FILE 指向 $DEPLOY/atrium.env（主 compose 的 syncsd 固定读取该文件）"
  fi
  printf '校验 Matrix 配置…\n' >&2
  if ! "$DIR/setup.sh" --check >&2; then
    die "配置校验失败，未启动 syncsd"
  fi
  printf '运行 setup.sh…\n' >&2
  if ! "$DIR/setup.sh" >&2; then
    die "setup.sh 执行失败，Matrix 配置未收敛"
  fi
  printf '启动主 compose 的 syncsd…\n' >&2
  if ! bounded 300 docker compose --env-file "$DEPLOY/atrium.env" \
    -f "$DEPLOY/compose.yaml" -f "$DEPLOY/compose.postgres.yaml" \
    --profile matrix up -d syncsd >&2; then
    die "启动 syncsd 失败或超时"
  fi
  wait_main_service_running syncsd || die "syncsd 未进入 running 状态"
  local -a names=(syncsd "${SERVICES[@]}")
  printf '{"enabled":true,"services":'
  print_service_name_array "${names[@]}"
  printf '}\n'
}

cmd_disable() {
  [ "$#" -eq 0 ] || die "disable 不接受参数"
  require_docker
  require_main_deploy
  local -a names=(syncsd)
  printf '停止主 compose 的 syncsd…\n' >&2
  if ! bounded 120 docker compose --env-file "$DEPLOY/atrium.env" \
    -f "$DEPLOY/compose.yaml" -f "$DEPLOY/compose.postgres.yaml" \
    --profile matrix stop syncsd >&2; then
    die "停止 syncsd 失败或超时"
  fi
  build_compose
  if [ -f "$MATRIX_ENV" ]; then
    printf '停止 Matrix 层服务…\n' >&2
    if ! bounded 120 "${COMPOSE[@]}" stop "${SERVICES[@]}" >&2; then
      die "停止 Matrix 层服务失败或超时"
    fi
    names+=("${SERVICES[@]}")
  else
    printf 'Matrix 尚未配置，跳过 Matrix 层服务。\n' >&2
  fi
  printf '{"enabled":false,"services":'
  print_service_name_array "${names[@]}"
  printf '}\n'
}

cmd_restart() {
  [ "$#" -ge 1 ] || die "restart 至少需要一个服务名"
  local service
  for service in "$@"; do
    validate_service "$service"
  done
  require_docker
  build_compose
  [ -f "$MATRIX_ENV" ] || die "Matrix 尚未配置：先运行 setup.sh 或 control.sh apply"
  "${COMPOSE[@]}" restart "$@"
}

cmd_logs() {
  [ "$#" -ge 1 ] || die "logs 需要服务名"
  local service="$1"
  shift
  validate_service "$service"
  local tail_n=200
  while [ "$#" -gt 0 ]; do
    case "$1" in
      --tail)
        [ "$#" -ge 2 ] || die "--tail 需要一个行数"
        tail_n="$2"
        shift 2
        ;;
      *)
        die "未知参数：$1（仅支持 --tail <行数>）"
        ;;
    esac
  done
  case "$tail_n" in
    ''|*[!0-9]*) die "--tail 必须是正整数" ;;
  esac
  [ "$tail_n" -gt 0 ] && [ "$tail_n" -le 100000 ] || die "--tail 必须在 1..100000 之间"
  require_docker
  build_compose
  [ -f "$MATRIX_ENV" ] || die "Matrix 尚未配置：先运行 setup.sh 或 control.sh apply"
  "${COMPOSE[@]}" logs --no-color --tail "$tail_n" "$service"
}

main() {
  [ "$#" -ge 1 ] || { usage; exit 2; }
  local command="$1"
  shift
  case "$command" in
    status) cmd_status "$@" ;;
    apply) cmd_apply "$@" ;;
    enable) cmd_enable "$@" ;;
    disable) cmd_disable "$@" ;;
    restart) cmd_restart "$@" ;;
    logs) cmd_logs "$@" ;;
    -h|--help) usage ;;
    *)
      printf '错误：未知命令 %s\n' "$command" >&2
      usage
      exit 2
      ;;
  esac
}

main "$@"
