#!/usr/bin/env bash
# 从 native 备份恢复；默认要求输入 yes，--yes 跳过确认。
set -euo pipefail

[ "$(id -u)" -eq 0 ] || { echo "请使用 root 或 sudo 运行" >&2; exit 1; }
BACKUP="${1:-}"
CONFIRM="${2:-}"
[ -n "$BACKUP" ] && [ -d "$BACKUP" ] || { echo "用法：$0 <备份目录> [--yes]" >&2; exit 1; }
[ -f "$BACKUP/database.sql.gz" ] && [ -f "$BACKUP/config-data.tar.gz" ] || { echo "备份目录不完整" >&2; exit 1; }
gzip -t "$BACKUP/database.sql.gz"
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

set -a
# shellcheck disable=SC1091
. /etc/atrium/atrium.env
set +a

echo "恢复数据库…"
psql -v ON_ERROR_STOP=1 "$ATRIUM_DATABASE_URL" <<'SQL'
DROP SCHEMA IF EXISTS public CASCADE;
CREATE SCHEMA public;
SQL
gunzip -c "$BACKUP/database.sql.gz" | psql -v ON_ERROR_STOP=1 "$ATRIUM_DATABASE_URL"

echo "启动服务…"
for unit in atrium-identityd.service atrium-syncsd.service atrium-archiver.service; do
  systemctl start "$unit" 2>/dev/null || true
done

curl -skf https://127.0.0.1:8443/healthz >/dev/null && echo "恢复完成，健康检查通过" || echo "恢复完成，但健康检查失败，请查看 journalctl -u atrium-identityd.service"
