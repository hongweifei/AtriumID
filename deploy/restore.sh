#!/usr/bin/env bash
# 从 deploy/backup.sh 生成的目录恢复容器部署。
set -euo pipefail

DIR="$(cd "$(dirname "$0")" && pwd)"
BACKUP="${1:-}"
CONFIRM="${2:-}"
START="${3:-}"
[ -n "$BACKUP" ] && [ -d "$BACKUP" ] || { echo "用法：$0 <备份目录> [--yes] [--no-start]" >&2; exit 1; }
[ -f "$DIR/atrium.env" ] || { echo "缺少 deploy/atrium.env，无法确定数据库连接" >&2; exit 1; }

set -a
# shellcheck disable=SC1091
. "$DIR/atrium.env"
set +a
DB_URL="${ATRIUM_DATABASE_URL:-}"
case "$DB_URL" in
  postgres://*|postgresql://*) DB_BACKEND=postgres; DB_ARTIFACT=database.sql.gz ;;
  libsql://*)
    cat >&2 <<'MSG'
远程 libSQL（Turso）由 Turso 托管恢复，本脚本不提供回退。
请使用 Turso 控制台、Turso 时间点恢复或 `turso db shell` 导入备份，再单独恢复 deploy/secrets 与 deploy/data/archiver。
MSG
    exit 1
    ;;
  file://*|file:*|/var/lib/atrium/*) DB_BACKEND=libsql-local; DB_ARTIFACT=database.db.tar.gz ;;
  *://*)
    echo "错误：不支持的数据库地址协议：$DB_URL" >&2
    exit 1
    ;;
  '')
    echo "错误：atrium.env 缺少 ATRIUM_DATABASE_URL" >&2
    exit 1
    ;;
  *) DB_BACKEND=libsql-local; DB_ARTIFACT=database.db.tar.gz ;;
esac

for file in "$DB_ARTIFACT" secrets.tar.gz; do
  [ -f "$BACKUP/$file" ] || { echo "缺少 $file" >&2; exit 1; }
done

# Verify the snapshot before the destructive restore.
gzip -t "$BACKUP/$DB_ARTIFACT"
if [ "$DB_BACKEND" = "libsql-local" ]; then
  tar -tzf "$BACKUP/$DB_ARTIFACT" >/dev/null
fi
tar -tzf "$BACKUP/secrets.tar.gz" >/dev/null
if [ -f "$BACKUP/SHA256SUMS" ]; then
  if command -v sha256sum >/dev/null 2>&1; then VERIFY=(sha256sum -c); else VERIFY=(shasum -a 256 -c); fi
  (cd "$BACKUP" && "${VERIFY[@]}" SHA256SUMS)
fi

COMPOSE=(docker compose --env-file "$DIR/atrium.env" -f "$DIR/compose.yaml")
if [ "$DB_BACKEND" = "postgres" ]; then
  COMPOSE+=(-f "$DIR/compose.postgres.yaml")
fi

if [ "$CONFIRM" != "--yes" ]; then
  read -r -p "恢复会覆盖数据库与密钥，确认继续？输入 yes：" answer
  [ "$answer" = "yes" ] || { echo "已取消"; exit 1; }
fi

"${COMPOSE[@]}" --profile matrix --profile archive stop identityd syncsd archiver 2>/dev/null || true
if [ "$DB_BACKEND" = "postgres" ]; then
  "${COMPOSE[@]}" up -d --wait postgres
  "${COMPOSE[@]}" exec -T postgres psql -U atrium -d atrium -v ON_ERROR_STOP=1 -c 'DROP SCHEMA IF EXISTS public CASCADE; CREATE SCHEMA public;'
  gunzip -c "$BACKUP/database.sql.gz" | "${COMPOSE[@]}" exec -T postgres psql -U atrium -d atrium -v ON_ERROR_STOP=1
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
  # 服务已停止；移除旧数据库与 WAL/SHM 后解包备份，并把属主恢复为 65532。
  "${COMPOSE[@]}" run --rm --no-deps -T permissions sh -c '
    set -e
    rel="$1"
    cd /data
    rm -f "$rel" "$rel-wal" "$rel-shm"
    tar -xzf - -C /data
  ' sh "$REL_PATH" < "$BACKUP/database.db.tar.gz"
  "${COMPOSE[@]}" run --rm --no-deps permissions >/dev/null
fi
tar -C "$DIR" -xzf "$BACKUP/secrets.tar.gz"
[ -f "$BACKUP/archiver-store.tar.gz" ] && tar -C "$DIR" -xzf "$BACKUP/archiver-store.tar.gz"

if [ "$START" = "--no-start" ]; then
  echo "恢复完成；按 --no-start 要求未启动服务。请先部署与快照匹配的二进制。"
  exit 0
fi
PROFILES=()
if [ -n "${ATRIUM_ARCHIVER_USER_ID:-}" ]; then
  PROFILES=(--profile matrix --profile archive)
elif [ -n "${ATRIUM_MATRIX_AS_TOKEN:-}" ]; then
  PROFILES=(--profile matrix)
fi
"${COMPOSE[@]}" "${PROFILES[@]}" up -d
echo "恢复完成。"
