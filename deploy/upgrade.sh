#!/usr/bin/env bash
# 安全升级与回滚：快照、迁移状态检查、应用迁移、从快照恢复。
#
# 迁移是只进不退的；回滚意味着停服、恢复升级前的数据库/密钥快照，并部署快照对应的
# 二进制。本脚本不会执行不可靠的 down 迁移，也不会在恢复前的数据库上启动新二进制。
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
  status                    显示已应用/待应用/校验不一致的迁移
  snapshot                  记录迁移状态并生成带校验和的升级前快照
  apply --yes               校验状态、快照、构建并执行迁移、重启服务
  verify <备份目录>         校验快照压缩包与 SHA256SUMS
  rollback <备份目录>       校验快照、恢复数据库与密钥，但保持服务停止
EOF
  exit 1
}

migrate() {
  "${COMPOSE[@]}" run --rm --no-deps identityd /usr/local/bin/identityd migrate "$@"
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
请先在 Turso 侧完成数据库快照或时间点恢复准备，再按受控流程手动执行迁移与回滚。
MSG
    exit 1
  fi
  umask 077
  mkdir -p "$out"
  require_postgres
  migrate status --json > "$out/migration-status.before.json"
  git -C "$DIR/.." rev-parse HEAD > "$out/revision.txt" 2>/dev/null || true
  "${COMPOSE[@]}" images > "$out/images.txt" 2>/dev/null || true
  ATRIUM_BACKUP_DIR="$out" "$DIR/backup.sh"
  verify_snapshot "$out" >/dev/null
  echo "升级前快照：$out"
}

case "${1:-}" in
  status)
    require_postgres
    migrate status "${@:2}"
    ;;
  snapshot)
    snapshot
    ;;
  verify)
    [ -n "${2:-}" ] || usage
    verify_snapshot "$2"
    ;;
  apply)
    [ "${2:-}" = "--yes" ] || { echo "apply 会构建镜像并执行迁移，追加 --yes 确认" >&2; exit 1; }
    require_postgres
    echo "检查迁移状态…"
    migrate status --require-consistent
    echo "生成升级前快照…"
    snapshot
    echo "构建身份服务镜像…"
    "${COMPOSE[@]}" build identityd syncsd
    echo "停止身份服务，避免运行中的二进制连接迁移中的数据库…"
    "${COMPOSE[@]}" stop identityd syncsd
    echo "执行迁移…"
    if ! migrate up; then
      echo "迁移失败：数据库可能处于部分迁移状态。服务已停止；使用 $0 rollback $SNAPSHOT_DIR 恢复。" >&2
      exit 1
    fi
    if ! migrate status --require-current; then
      echo "迁移后状态不一致。服务保持停止；使用 $0 rollback $SNAPSHOT_DIR 恢复。" >&2
      exit 1
    fi
    echo "重启服务…"
    "${COMPOSE[@]}" up -d identityd syncsd
    echo "升级完成。如启动失败，使用：$0 rollback $SNAPSHOT_DIR"
    ;;
  rollback)
    [ -n "${2:-}" ] || usage
    verify_snapshot "$2"
    echo "恢复升级前快照；服务将保持停止，避免新二进制重新执行前向迁移。"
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
  3. 运行 $0 status 确认数据库版本与二进制一致。
INFO
    ;;
  *)
    usage
    ;;
esac
