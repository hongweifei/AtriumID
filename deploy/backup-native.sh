#!/usr/bin/env bash
# 备份原生部署：数据库、配置、证书、签名密钥与归档状态。
# 数据库按 ATRIUM_DATABASE_URL 协议分支：
#   - PostgreSQL：pg_dump，产物 database.sql.gz；
#   - 本地 libSQL 文件：优先 sqlite3 .backup（database.db.gz）；缺少 sqlite3 时
#     停止服务后打包数据库与 WAL/SHM（database.db.tar.gz）；
#   - 远程 Turso（libsql://）：由 Turso 托管备份，本脚本直接拒绝。
set -euo pipefail

[ "$(id -u)" -eq 0 ] || { echo "请使用 root 或 sudo 运行" >&2; exit 1; }
ENV_FILE=/etc/atrium/atrium.env
[ -f "$ENV_FILE" ] || { echo "未找到 $ENV_FILE" >&2; exit 1; }
set -a
# shellcheck disable=SC1090
. "$ENV_FILE"
set +a

DB_URL="${ATRIUM_DATABASE_URL:-}"
case "$DB_URL" in
  postgres://*|postgresql://*) DB_BACKEND=postgres ;;
  libsql://*) DB_BACKEND=libsql-remote ;;
  file://*|file:*|/*|[A-Za-z]:[\\/]*) DB_BACKEND=libsql-local ;;
  *://*)
    echo "错误：不支持的数据库地址协议：$DB_URL" >&2
    exit 1
    ;;
  '')
    echo "错误：环境文件缺少 ATRIUM_DATABASE_URL" >&2
    exit 1
    ;;
  *) DB_BACKEND=libsql-local ;;
esac

if [ "$DB_BACKEND" = "libsql-remote" ]; then
  cat >&2 <<'MSG'
远程 libSQL（Turso）由 Turso 托管备份，本脚本不提供回退。
请使用 Turso 控制台、Turso 计划备份或 `turso db dump` 完成数据库备份，再单独备份 /etc/atrium 与 /var/lib/atrium（排除数据库运行文件）。
MSG
  exit 1
fi

DIR="$(cd "$(dirname "$0")" && pwd)"
STAMP="$(date -u +%Y%m%dT%H%M%SZ)"
OUT="$DIR/backups-native/$STAMP"
umask 077
mkdir -p "$OUT"

STOPPED=()
restart_stopped() {
  if [ "${#STOPPED[@]}" -gt 0 ]; then
    for unit in "${STOPPED[@]}"; do
      systemctl start "$unit" 2>/dev/null || true
    done
    STOPPED=()
  fi
}
trap restart_stopped EXIT

if [ "$DB_BACKEND" = "postgres" ]; then
  echo "导出数据库…"
  pg_dump --clean --if-exists "$ATRIUM_DATABASE_URL" | gzip > "$OUT/database.sql.gz"
  gzip -t "$OUT/database.sql.gz"
  DB_ARTIFACT=database.sql.gz
else
  LOCAL_PATH="${DB_URL}"
  case "$LOCAL_PATH" in
    file://*) LOCAL_PATH="${LOCAL_PATH#file://}" ;;
    file:*) LOCAL_PATH="${LOCAL_PATH#file:}" ;;
  esac
  [ -f "$LOCAL_PATH" ] || { echo "未找到本地 libSQL 数据库文件：$LOCAL_PATH" >&2; exit 1; }

  if command -v sqlite3 >/dev/null 2>&1; then
    echo "导出一致的 libSQL 数据库快照（sqlite3 .backup）…"
    tmp="$(mktemp "$(dirname "$LOCAL_PATH")/.atrium-backup.XXXXXX")"
    rm -f "$tmp"
    if ! sqlite3 "$LOCAL_PATH" ".backup '$tmp'"; then
      rm -f "$tmp"
      echo "sqlite3 .backup 失败" >&2
      exit 1
    fi
    gzip -c "$tmp" > "$OUT/database.db.gz"
    rm -f "$tmp"
    gzip -t "$OUT/database.db.gz"
    DB_ARTIFACT=database.db.gz
  else
    echo "未找到 sqlite3，停止服务后打包数据库文件与 WAL/SHM…"
    for unit in atrium-identityd.service atrium-syncsd.service atrium-archiver.service; do
      if systemctl is-active --quiet "$unit" 2>/dev/null; then
        systemctl stop "$unit"
        STOPPED+=("$unit")
      fi
    done
    db_dir="$(dirname "$LOCAL_PATH")"
    db_base="$(basename "$LOCAL_PATH")"
    files=()
    for f in "$db_base" "$db_base-wal" "$db_base-shm"; do
      [ -f "$db_dir/$f" ] && files+=("$f")
    done
    tar -C "$db_dir" -czf "$OUT/database.db.tar.gz" "${files[@]}"
    gzip -t "$OUT/database.db.tar.gz"
    tar -tzf "$OUT/database.db.tar.gz" >/dev/null
    DB_ARTIFACT=database.db.tar.gz
    restart_stopped
  fi
fi

echo "打包配置与密钥…"
tar -C / --exclude='var/lib/atrium/logs' -czf "$OUT/config-data.tar.gz" etc/atrium var/lib/atrium
tar -tzf "$OUT/config-data.tar.gz" >/dev/null
if command -v sha256sum >/dev/null 2>&1; then
  HASH=(sha256sum)
else
  HASH=(shasum -a 256)
fi
(cd "$OUT" && "${HASH[@]}" "$DB_ARTIFACT" config-data.tar.gz > SHA256SUMS)

if [ "$DB_BACKEND" = "postgres" ]; then
  DB_DESC="PostgreSQL 数据库（database.sql.gz）"
elif [ "$DB_ARTIFACT" = "database.db.gz" ]; then
  DB_DESC="本地 libSQL 数据库（database.db.gz，sqlite3 在线备份）"
else
  DB_DESC="本地 libSQL 数据库（database.db.tar.gz，停止服务后含 WAL/SHM 的打包）"
fi
cat <<INFO
备份完成：$OUT
包含${DB_DESC}、环境文件、TLS 证书、签名密钥、字段密钥、归档存储与 bootstrap.json。
config-data.tar.gz 含私钥与一次性凭据，必须加密存放；恢复时以 dedicated 数据库产物覆盖其中的数据库文件。
INFO
