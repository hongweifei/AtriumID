#!/usr/bin/env bash
# 单机备份：数据库、密钥目录与归档参与者状态。
set -euo pipefail

DIR="$(cd "$(dirname "$0")" && pwd)"
STAMP="$(date -u +%Y%m%dT%H%M%SZ)"
OUT="$DIR/backups/$STAMP"
umask 077
mkdir -p "$OUT"

docker compose --env-file "$DIR/atrium.env" -f "$DIR/compose.yaml" -f "$DIR/compose.postgres.yaml" exec -T postgres \
  pg_dump -U atrium -d atrium | gzip > "$OUT/database.sql.gz"
tar -C "$DIR" -czf "$OUT/secrets.tar.gz" secrets
tar -C "$DIR" -czf "$OUT/archiver-store.tar.gz" data/archiver

cat <<INFO
备份完成：$OUT
包含数据库、签名与字段密钥、归档参与者状态。
secrets.tar.gz 含私钥，必须加密存放；恢复时保持目录权限为 0600。
INFO
