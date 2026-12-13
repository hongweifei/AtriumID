#!/usr/bin/env bash
# 备份原生部署：数据库、配置、证书、签名密钥与归档状态。
set -euo pipefail

[ "$(id -u)" -eq 0 ] || { echo "请使用 root 或 sudo 运行" >&2; exit 1; }
ENV_FILE=/etc/atrium/atrium.env
[ -f "$ENV_FILE" ] || { echo "未找到 $ENV_FILE" >&2; exit 1; }
set -a
# shellcheck disable=SC1090
. "$ENV_FILE"
set +a

DIR="$(cd "$(dirname "$0")" && pwd)"
STAMP="$(date -u +%Y%m%dT%H%M%SZ)"
OUT="$DIR/backups-native/$STAMP"
umask 077
mkdir -p "$OUT"

echo "导出数据库…"
pg_dump --clean --if-exists "$ATRIUM_DATABASE_URL" | gzip > "$OUT/database.sql.gz"
gzip -t "$OUT/database.sql.gz"

echo "打包配置与密钥…"
tar -C / --exclude='var/lib/atrium/logs' -czf "$OUT/config-data.tar.gz" etc/atrium var/lib/atrium
tar -tzf "$OUT/config-data.tar.gz" >/dev/null
if command -v sha256sum >/dev/null 2>&1; then
  HASH=(sha256sum)
else
  HASH=(shasum -a 256)
fi
(cd "$OUT" && "${HASH[@]}" database.sql.gz config-data.tar.gz > SHA256SUMS)

cat <<INFO
备份完成：$OUT
包含数据库、环境文件、TLS 证书、签名密钥、字段密钥、归档存储与 bootstrap.json。
config-data.tar.gz 含私钥与一次性凭据，必须加密存放。
INFO
