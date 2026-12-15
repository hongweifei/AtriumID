#!/usr/bin/env bash
# 从 native 备份恢复；默认要求输入 yes，--yes 跳过确认。
# 数据库按 ATRIUM_DATABASE_URL 协议分支；远程 Turso 由 Turso 托管恢复，本脚本直接拒绝。
set -euo pipefail

[ "$(id -u)" -eq 0 ] || { echo "请使用 root 或 sudo 运行" >&2; exit 1; }
BACKUP="${1:-}"
CONFIRM="${2:-}"
[ -n "$BACKUP" ] && [ -d "$BACKUP" ] || { echo "用法：$0 <备份目录> [--yes]" >&2; exit 1; }
[ -f "$BACKUP/config-data.tar.gz" ] || { echo "备份目录不完整：缺少 config-data.tar.gz" >&2; exit 1; }
[ -f /etc/atrium/atrium.env ] || { echo "缺少 /etc/atrium/atrium.env，无法确定数据库连接" >&2; exit 1; }

set -a
# shellcheck disable=SC1091
. /etc/atrium/atrium.env
set +a
DB_URL="${ATRIUM_DATABASE_URL:-}"
DB_ARTIFACT=""
case "$DB_URL" in
  postgres://*|postgresql://*) DB_BACKEND=postgres; DB_ARTIFACT=database.sql.gz ;;
  libsql://*)
    cat >&2 <<'MSG'
远程 libSQL（Turso）由 Turso 托管恢复，本脚本不提供回退。
请使用 Turso 控制台、Turso 时间点恢复或 `turso db shell` 导入备份，再单独恢复 /etc/atrium 与 /var/lib/atrium。
MSG
    exit 1
    ;;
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

if [ "$DB_BACKEND" = "libsql-local" ]; then
  if [ -f "$BACKUP/database.db.gz" ]; then
    DB_ARTIFACT=database.db.gz
  elif [ -f "$BACKUP/database.db.tar.gz" ]; then
    DB_ARTIFACT=database.db.tar.gz
  else
    echo "缺少 database.db.gz 或 database.db.tar.gz" >&2
    exit 1
  fi
fi
[ -f "$BACKUP/$DB_ARTIFACT" ] || { echo "缺少 $DB_ARTIFACT" >&2; exit 1; }
gzip -t "$BACKUP/$DB_ARTIFACT"
if [ "$DB_BACKEND" = "libsql-local" ] && [ "$DB_ARTIFACT" = "database.db.tar.gz" ]; then
  tar -tzf "$BACKUP/$DB_ARTIFACT" >/dev/null
fi
tar -tzf "$BACKUP/config-data.tar.gz" >/dev/null
if [ -f "$BACKUP/SHA256SUMS" ]; then
  if command -v sha256sum >/dev/null 2>&1; then VERIFY=(sha256sum -c); else VERIFY=(shasum -a 256 -c); fi
  (cd "$BACKUP" && "${VERIFY[@]}" SHA256SUMS)
fi
if [ "$CONFIRM" != "--yes" ]; then
  read -r -p "恢复会覆盖配置、密钥与数据库，确认继续？输入 yes：" answer
  [ "$answer" = "yes" ] || { echo "已取消"; exit 1; }
fi

echo "停止服务…"
for unit in atrium-identityd.service atrium-syncsd.service atrium-archiver.service; do
  systemctl stop "$unit" 2>/dev/null || true
done

echo "恢复配置与密钥…"
tar -C / -xzf "$BACKUP/config-data.tar.gz"
chown -R atrium:atrium /var/lib/atrium
chown root:atrium /etc/atrium/atrium.env
chmod 0640 /etc/atrium/atrium.env

if [ "$DB_BACKEND" = "postgres" ]; then
  echo "恢复数据库…"
  psql -v ON_ERROR_STOP=1 "$ATRIUM_DATABASE_URL" <<'SQL'
DROP SCHEMA IF EXISTS public CASCADE;
CREATE SCHEMA public;
SQL
  gunzip -c "$BACKUP/database.sql.gz" | psql -v ON_ERROR_STOP=1 "$ATRIUM_DATABASE_URL"
else
  echo "恢复本地 libSQL 数据库…"
  LOCAL_PATH="${DB_URL}"
  case "$LOCAL_PATH" in
    file://*) LOCAL_PATH="${LOCAL_PATH#file://}" ;;
    file:*) LOCAL_PATH="${LOCAL_PATH#file:}" ;;
  esac
  db_dir="$(dirname "$LOCAL_PATH")"
  db_base="$(basename "$LOCAL_PATH")"
  mkdir -p "$db_dir"
  rm -f "$LOCAL_PATH" "$LOCAL_PATH-wal" "$LOCAL_PATH-shm"
  if [ "$DB_ARTIFACT" = "database.db.gz" ]; then
    tmp="$(mktemp "$db_dir/.atrium-restore.XXXXXX")"
    gunzip -c "$BACKUP/database.db.gz" > "$tmp"
    mv -f "$tmp" "$LOCAL_PATH"
  else
    tar -C "$db_dir" -xzf "$BACKUP/database.db.tar.gz"
  fi
  chown -R atrium:atrium /var/lib/atrium
  for f in "$LOCAL_PATH" "$LOCAL_PATH-wal" "$LOCAL_PATH-shm"; do
    [ -e "$f" ] && chown atrium:atrium "$f"
  done
  chmod 0600 "$LOCAL_PATH" 2>/dev/null || true
fi

echo "启动服务…"
for unit in atrium-identityd.service atrium-syncsd.service atrium-archiver.service; do
  systemctl start "$unit" 2>/dev/null || true
done

curl -skf https://127.0.0.1:8443/healthz >/dev/null && echo "恢复完成，健康检查通过" || echo "恢复完成，但健康检查失败，请查看 journalctl -u atrium-identityd.service"
