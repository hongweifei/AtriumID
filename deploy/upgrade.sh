#!/usr/bin/env bash
# 安全升级与回滚：快照数据库、密钥与归档状态，构建镜像、执行安全结构对账并重启服务，从快照恢复。
#
# 最新结构位于 schema/postgres.sql 与 schema/libsql.sql。启动路径会自动对空数据库初始化，
# 并对已有数据库执行安全增量对账；破坏性差异会被拒绝并给出人工操作清单。
# apply 在停止服务后使用新镜像显式执行安全对账，失败时不会启动服务，可用快照恢复。
set -euo pipefail

DIR="$(cd "$(dirname "$0")" && pwd)"
ENV_FILE="$DIR/atrium.env"
[ -f "$ENV_FILE" ] || { echo "缺少 $ENV_FILE：请先完成账号服务器部署" >&2; exit 1; }
command -v docker >/dev/null 2>&1 || { echo "需要 Docker 与 Compose" >&2; exit 1; }

set -a
# shellcheck disable=SC1091
. "$ENV_FILE"
set +a
DB_URL="${ATRIUM_DATABASE_URL:-}"
case "$DB_URL" in
  postgres://*|postgresql://*) DB_BACKEND=postgres ;;
  libsql://*) DB_BACKEND=libsql-remote ;;
  file://*|file:*|/var/lib/atrium/*) DB_BACKEND=libsql-local ;;
  *://*)
    echo "错误：不支持的数据库地址协议：$DB_URL" >&2
    exit 1
    ;;
  '')
    echo "错误：atrium.env 缺少 ATRIUM_DATABASE_URL" >&2
    exit 1
    ;;
  *) DB_BACKEND=libsql-local ;;
esac

COMPOSE=(docker compose --env-file "$ENV_FILE" -f "$DIR/compose.yaml")
if [ "$DB_BACKEND" = "postgres" ]; then
  COMPOSE+=(-f "$DIR/compose.postgres.yaml")
fi
COMPOSE+=(-f "$DIR/compose.env.yaml")

usage() {
  cat >&2 <<EOF
用法：$0 <命令> [选项]

命令：
  snapshot                  生成带校验和的升级前快照
  apply --yes               生成快照、构建镜像、安全结构对账并重启服务
  verify <备份目录>         校验快照压缩包与 SHA256SUMS
  rollback <备份目录>       校验快照、恢复数据库与密钥，但保持服务停止
EOF
  exit 1
}

require_postgres() {
  if [ "$DB_BACKEND" = "postgres" ]; then
    "${COMPOSE[@]}" up -d --wait postgres >/dev/null
  fi
}

checksum_manifest() {
  if command -v sha256sum >/dev/null 2>&1; then
    (cd "$1" && sha256sum -c SHA256SUMS)
  else
    (cd "$1" && shasum -a 256 -c SHA256SUMS)
  fi
}

verify_snapshot() {
  local snapshot="$1" db_artifact
  [ -d "$snapshot" ] || { echo "快照目录不存在：$snapshot" >&2; exit 1; }
  case "$DB_BACKEND" in
    postgres) db_artifact=database.sql.gz ;;
    libsql-local) db_artifact=database.db.tar.gz ;;
    libsql-remote)
      echo "远程 libSQL（Turso）由 Turso 托管备份，本脚本没有本地数据库快照可校验。" >&2
      exit 1
      ;;
  esac
  for file in "$db_artifact" secrets.tar.gz SHA256SUMS; do
    [ -f "$snapshot/$file" ] || { echo "快照缺少 $file" >&2; exit 1; }
  done
  gzip -t "$snapshot/$db_artifact"
  if [ "$DB_BACKEND" = "libsql-local" ]; then
    tar -tzf "$snapshot/$db_artifact" >/dev/null
  fi
  tar -tzf "$snapshot/secrets.tar.gz" >/dev/null
  checksum_manifest "$snapshot"
  echo "快照校验通过：$snapshot"
}

snapshot() {
  local stamp out
  stamp="$(date -u +%Y%m%dT%H%M%SZ)"
  out="$DIR/backups/upgrade-$stamp"
  SNAPSHOT_DIR="$out"
  if [ "$DB_BACKEND" = "libsql-remote" ]; then
    cat >&2 <<'MSG'
远程 libSQL（Turso）由 Turso 托管备份，upgrade.sh 无法生成升级前快照，不提供回退。
请先在 Turso 侧完成数据库快照或时间点恢复准备，再按受控流程升级与回滚。
MSG
    exit 1
  fi
  umask 077
  mkdir -p "$out"
  require_postgres
  git -C "$DIR/.." rev-parse HEAD > "$out/revision.txt" 2>/dev/null || true
  "${COMPOSE[@]}" images > "$out/images.txt" 2>/dev/null || true
  ATRIUM_BACKUP_DIR="$out" "$DIR/backup.sh"
  verify_snapshot "$out" >/dev/null
  echo "升级前快照：$out"
}

case "${1:-}" in
  snapshot)
    snapshot
    ;;
  verify)
    [ -n "${2:-}" ] || usage
    verify_snapshot "$2"
    ;;
  apply)
    [ "${2:-}" = "--yes" ] || { echo "apply 会构建镜像并重启服务，追加 --yes 确认" >&2; exit 1; }
    require_postgres
    echo "生成升级前快照…"
    snapshot
    echo "构建身份服务镜像…"
    "${COMPOSE[@]}" build identityd syncsd
    echo "检查数据库结构对账计划…"
    if ! "${COMPOSE[@]}" run --rm --no-deps identityd /usr/local/bin/identityd schema plan; then
      cat >&2 <<'MSG'
结构对账计划需要人工操作，未停止服务，未修改数据库。
请按上方清单在维护窗口处理差异，并保留升级前快照。
MSG
      exit 1
    fi
    echo "停止身份服务…"
    "${COMPOSE[@]}" stop identityd syncsd
    echo "执行安全结构对账…"
    if ! "${COMPOSE[@]}" run --rm --no-deps identityd /usr/local/bin/identityd schema apply; then
      cat >&2 <<MSG
结构对账失败：服务保持停止，数据库未执行破坏性变更，安全增量在事务内整体回滚。
请使用 identityd schema plan 查看具体人工操作项，并在备份后显式处理。
快照位于 $SNAPSHOT_DIR，可使用 $0 rollback $SNAPSHOT_DIR 恢复。
MSG
      exit 1
    fi
    echo "启动新版本服务…"
    if ! "${COMPOSE[@]}" up -d identityd syncsd; then
      echo "启动失败：服务未就绪。使用 $0 rollback $SNAPSHOT_DIR 恢复。" >&2
      exit 1
    fi
    echo "升级完成。如启动失败，使用：$0 rollback $SNAPSHOT_DIR"
    ;;
  rollback)
    [ -n "${2:-}" ] || usage
    verify_snapshot "$2"
    echo "恢复升级前快照；服务将保持停止。"
    "$DIR/restore.sh" "$2" --yes --no-start
    compose_hint="docker compose --env-file atrium.env -f compose.yaml"
    if [ "$DB_BACKEND" = "postgres" ]; then
      compose_hint="$compose_hint -f compose.postgres.yaml"
    fi
    compose_hint="$compose_hint -f compose.env.yaml up -d"
    cat <<INFO

回滚的数据与密钥已恢复，服务未启动。

下一步：
  1. 检出快照对应的代码版本（见 $2/revision.txt），或恢复其镜像。
  2. 构建并启动：$compose_hint
  3. 核对服务启动日志与健康检查。
INFO
    ;;
  *)
    usage
    ;;
esac
