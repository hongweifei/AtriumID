#!/usr/bin/env bash
# 单机备份：数据库、密钥目录与归档参与者状态。
# 数据库按 ATRIUM_DATABASE_URL 协议分支：
#   - PostgreSQL：pg_dump，产物 database.sql.gz；
#   - 本地 libSQL 文件：停止写入服务后打包数据库文件与 WAL/SHM，产物 database.db.tar.gz；
#   - 远程 Turso（libsql://）：由 Turso 托管备份，本脚本直接拒绝。
set -euo pipefail

DIR="$(cd "$(dirname "$0")" && pwd)"
[ -f "$DIR/atrium.env" ] || { echo "缺少 deploy/atrium.env，无法确定数据库连接" >&2; exit 1; }
set -a
# shellcheck disable=SC1091
. "$DIR/atrium.env"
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

if [ "$DB_BACKEND" = "libsql-remote" ]; then
  cat >&2 <<'MSG'
远程 libSQL（Turso）由 Turso 托管备份，本脚本不提供回退。
请使用 Turso 控制台、Turso 计划备份或 `turso db dump` 完成数据库备份，再单独备份 deploy/secrets 与 deploy/data/archiver。
MSG
  exit 1
fi

COMPOSE=(docker compose --env-file "$DIR/atrium.env" -f "$DIR/compose.yaml")
if [ "$DB_BACKEND" = "postgres" ]; then
  COMPOSE+=(-f "$DIR/compose.postgres.yaml")
fi

STAMP="$(date -u +%Y%m%dT%H%M%SZ)"
OUT="${ATRIUM_BACKUP_DIR:-$DIR/backups/$STAMP}"
umask 077
mkdir -p "$OUT"

STOPPED=()
restart_stopped() {
  if [ "${#STOPPED[@]}" -gt 0 ]; then
    "${COMPOSE[@]}" --profile matrix --profile archive up -d "${STOPPED[@]}" >/dev/null 2>&1 || true
    STOPPED=()
  fi
}
trap restart_stopped EXIT

if [ "$DB_BACKEND" = "postgres" ]; then
  "${COMPOSE[@]}" exec -T postgres \
    pg_dump -U atrium -d atrium | gzip > "$OUT/database.sql.gz"
  gzip -t "$OUT/database.sql.gz"
else
  LOCAL_PATH="${DB_URL}"
  case "$LOCAL_PATH" in
    file://*) LOCAL_PATH="${LOCAL_PATH#file://}" ;;
    file:*) LOCAL_PATH="${LOCAL_PATH#file:}" ;;
  esac
  case "$LOCAL_PATH" in
    /var/lib/atrium/*) ;;
    *)
      echo "错误：Docker 部署的本地 libSQL 文件必须位于持久化卷 /var/lib/atrium 内：$DB_URL" >&2
      exit 1
      ;;
  esac
  case "$LOCAL_PATH" in
    *'/../'*|*'/./'*|*/..|*/.)
      echo "错误：本地 libSQL 文件路径不能包含 . 或 .. 段：$DB_URL" >&2
      exit 1
      ;;
  esac
  REL_PATH="${LOCAL_PATH#/var/lib/atrium/}"

  # 本地 libSQL 为单文件 WAL 模式，运行中的写入会使直接复制文件不一致。
  # 停止所有写入服务后再打包数据库文件及其 WAL/SHM，备份结束后按原状态重启。
  RUNNING="$("${COMPOSE[@]}" --profile matrix --profile archive ps --status running --services 2>/dev/null || true)"
  for svc in identityd syncsd archiver; do
    if printf '%s\n' "$RUNNING" | grep -qx "$svc"; then
      "${COMPOSE[@]}" --profile matrix --profile archive stop "$svc" >/dev/null
      STOPPED+=("$svc")
    fi
  done

  "${COMPOSE[@]}" run --rm --no-deps -T permissions sh -c '
    set -e
    rel="$1"
    cd /data
    [ -f "$rel" ] || { echo "未找到本地 libSQL 数据库文件：/data/$rel" >&2; exit 1; }
    set --
    for f in "$rel" "$rel-wal" "$rel-shm"; do
      [ -f "$f" ] && set -- "$@" "$f"
    done
    tar -czf - "$@"
  ' sh "$REL_PATH" > "$OUT/database.db.tar.gz"
  gzip -t "$OUT/database.db.tar.gz"
  tar -tzf "$OUT/database.db.tar.gz" >/dev/null
fi

tar -C "$DIR" -czf "$OUT/secrets.tar.gz" secrets
tar -C "$DIR" -czf "$OUT/archiver-store.tar.gz" data/archiver
tar -tzf "$OUT/secrets.tar.gz" >/dev/null
tar -tzf "$OUT/archiver-store.tar.gz" >/dev/null

if command -v sha256sum >/dev/null 2>&1; then
  HASH=(sha256sum)
else
  HASH=(shasum -a 256)
fi
if [ "$DB_BACKEND" = "postgres" ]; then
  (cd "$OUT" && "${HASH[@]}" database.sql.gz secrets.tar.gz archiver-store.tar.gz > SHA256SUMS)
else
  (cd "$OUT" && "${HASH[@]}" database.db.tar.gz secrets.tar.gz archiver-store.tar.gz > SHA256SUMS)
fi

restart_stopped

if [ "$DB_BACKEND" = "postgres" ]; then
  DB_DESC="PostgreSQL 数据库（database.sql.gz）"
else
  DB_DESC="本地 libSQL 数据库文件（database.db.tar.gz，含 WAL/SHM）"
fi
cat <<INFO
备份完成：$OUT
包含${DB_DESC}、签名与字段密钥、归档参与者状态。
secrets.tar.gz 含私钥，必须加密存放；恢复时保持目录权限为 0600。
INFO
