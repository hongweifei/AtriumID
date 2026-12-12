#!/usr/bin/env bash
# 卸载 native 服务；默认保留数据，--purge 一并删除。
set -euo pipefail

[ "$(id -u)" -eq 0 ] || { echo "请使用 root 或 sudo 运行" >&2; exit 1; }
PURGE=0
[ "${1:-}" = "--purge" ] && PURGE=1

for unit in atrium-identityd.service atrium-syncsd.service atrium-archiver.service \
  atrium-syncsd.path atrium-archiver.path atrium-sync-reload.path atrium-archive-reload.path; do
  systemctl disable --now "$unit" 2>/dev/null || true
done
rm -f /etc/systemd/system/atrium-identityd.service /etc/systemd/system/atrium-syncsd.service \
  /etc/systemd/system/atrium-archiver.service /etc/systemd/system/atrium-syncsd.path \
  /etc/systemd/system/atrium-archiver.path /etc/systemd/system/atrium-sync-reload.path \
  /etc/systemd/system/atrium-sync-reload.service /etc/systemd/system/atrium-archive-reload.path \
  /etc/systemd/system/atrium-archive-reload.service /etc/logrotate.d/atrium
systemctl daemon-reload

if [ "$PURGE" = "1" ]; then
  rm -rf /var/lib/atrium /etc/atrium /opt/atrium
  userdel atrium 2>/dev/null || true
  groupdel atrium 2>/dev/null || true
  echo "服务与数据已删除。"
else
  echo "服务已卸载；数据保留在 /var/lib/atrium 与 /etc/atrium。"
  echo "如需删除数据，重新执行：$0 --purge"
fi
