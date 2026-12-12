#!/usr/bin/env bash
# 从 deploy/backup.sh 生成的目录恢复容器部署。
set -euo pipefail

DIR="$(cd "$(dirname "$0")" && pwd)"
BACKUP="${1:-}"
[ -n "$BACKUP" ] && [ -d "$BACKUP" ] || { echo "用法：$0 <备份目录>" >&2; exit 1; }
for file in database.sql.gz secrets.tar.gz; do
  [ -f "$BACKUP/$file" ] || { echo "缺少 $file" >&2; exit 1; }
done
[ -f "$DIR/atrium.env" ] || { echo "缺少 deploy/atrium.env，无法确定数据库连接" >&2; exit 1; }

COMPOSE=(docker compose --env-file "$DIR/atrium.env" -f "$DIR/compose.yaml" -f "$DIR/compose.postgres.yaml")
read -r -p "恢复会覆盖数据库与密钥，确认继续？输入 yes：" answer
[ "$answer" = "yes" ] || { echo "已取消"; exit 1; }

"${COMPOSE[@]}" --profile matrix --profile archive stop identityd syncsd archiver 2>/dev/null || true
"${COMPOSE[@]}" up -d --wait postgres
"${COMPOSE[@]}" exec -T postgres psql -U atrium -d atrium -v ON_ERROR_STOP=1 -c 'DROP SCHEMA IF EXISTS public CASCADE; CREATE SCHEMA public;'
gunzip -c "$BACKUP/database.sql.gz" | "${COMPOSE[@]}" exec -T postgres psql -U atrium -d atrium -v ON_ERROR_STOP=1
tar -C "$DIR" -xzf "$BACKUP/secrets.tar.gz"
[ -f "$BACKUP/archiver-store.tar.gz" ] && tar -C "$DIR" -xzf "$BACKUP/archiver-store.tar.gz"

set -a
# shellcheck disable=SC1091
. "$DIR/atrium.env"
set +a
PROFILES=()
if [ -n "${ATRIUM_ARCHIVER_USER_ID:-}" ]; then
  PROFILES=(--profile matrix --profile archive)
elif [ -n "${ATRIUM_MATRIX_AS_TOKEN:-}" ]; then
  PROFILES=(--profile matrix)
fi
"${COMPOSE[@]}" "${PROFILES[@]}" up -d
echo "恢复完成。"
