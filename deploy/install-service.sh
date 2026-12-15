#!/usr/bin/env bash
# 注册 Linux 原生服务；首次启动后在浏览器完成安装。
set -euo pipefail

[ "$(id -u)" -eq 0 ] || { echo "请使用 root 或 sudo 运行" >&2; exit 1; }
SRC="$(cd "$(dirname "$0")" && pwd)"
INSTALL_DIR=/opt/atrium
DATA_DIR=/var/lib/atrium
CONFIG_DIR=/etc/atrium

command -v systemctl >/dev/null 2>&1 || { echo "需要 systemd" >&2; exit 1; }
[ -x "$SRC/identityd" ] || { echo "缺少 identityd" >&2; exit 1; }

if ! getent group atrium >/dev/null 2>&1; then
  groupadd --system atrium
fi
if ! getent passwd atrium >/dev/null 2>&1; then
  useradd --system --gid atrium --home-dir "$DATA_DIR" --shell /usr/sbin/nologin atrium
fi

install -d -m 0755 "$INSTALL_DIR"
install -d -m 0750 -o atrium -g atrium "$DATA_DIR"
install -d -m 0770 -o root -g atrium "$CONFIG_DIR"
install -d -m 0750 -o atrium -g atrium "$DATA_DIR/secrets" "$DATA_DIR/matrix" "$DATA_DIR/archiver"
install -m 0755 "$SRC/identityd" "$INSTALL_DIR/identityd"
[ -x "$SRC/syncsd" ] && install -m 0755 "$SRC/syncsd" "$INSTALL_DIR/syncsd"
[ -x "$SRC/archiver" ] && install -m 0755 "$SRC/archiver" "$INSTALL_DIR/archiver"
if [ -d "$SRC/matrix" ]; then
  install -d -m 0750 -o atrium -g atrium "$INSTALL_DIR/matrix"
  cp -a "$SRC/matrix/." "$INSTALL_DIR/matrix/"
fi

cat > /etc/systemd/system/atrium-identityd.service <<UNIT
[Unit]
Description=Atrium 账号服务器
After=network-online.target
Wants=network-online.target

[Service]
Type=simple
User=atrium
Group=atrium
UMask=0077
Environment=HOME=$DATA_DIR
ExecStart=$INSTALL_DIR/identityd --env-file $CONFIG_DIR/atrium.env
Restart=on-failure
RestartSec=5s
NoNewPrivileges=true
PrivateTmp=true
ProtectSystem=strict
ProtectHome=true
ReadWritePaths=$DATA_DIR $CONFIG_DIR

[Install]
WantedBy=multi-user.target
UNIT

cat > /etc/systemd/system/atrium-syncsd.service <<UNIT
[Unit]
Description=Atrium Matrix 同步服务
After=network-online.target atrium-identityd.service
Wants=network-online.target

[Service]
Type=simple
User=atrium
Group=atrium
UMask=0077
Environment=HOME=$DATA_DIR
ExecStart=$INSTALL_DIR/syncsd --env-file $CONFIG_DIR/atrium.env
Restart=on-failure
RestartSec=5s
NoNewPrivileges=true
PrivateTmp=true
ProtectSystem=strict
ProtectHome=true
ReadWritePaths=$DATA_DIR $CONFIG_DIR
UNIT

cat > /etc/systemd/system/atrium-syncsd.path <<UNIT
[Unit]
Description=Atrium 同步服务开关

[Path]
PathExists=$DATA_DIR/matrix.enabled
Unit=atrium-syncsd.service

[Install]
WantedBy=multi-user.target
UNIT

cat > /etc/systemd/system/atrium-archiver.service <<UNIT
[Unit]
Description=Atrium 组织归档参与者
After=network-online.target atrium-identityd.service atrium-syncsd.service

[Service]
Type=simple
User=atrium
Group=atrium
UMask=0077
Environment=HOME=$DATA_DIR
EnvironmentFile=$CONFIG_DIR/atrium.env
ExecStart=$INSTALL_DIR/archiver
Restart=on-failure
RestartSec=5s
NoNewPrivileges=true
PrivateTmp=true
ProtectSystem=strict
ProtectHome=true
ReadWritePaths=$DATA_DIR $CONFIG_DIR
UNIT

cat > /etc/systemd/system/atrium-sync-reload.path <<UNIT
[Unit]
Description=Atrium 同步服务配置重载

[Path]
PathExists=$DATA_DIR/sync.reload
Unit=atrium-sync-reload.service

[Install]
WantedBy=multi-user.target
UNIT

cat > /etc/systemd/system/atrium-sync-reload.service <<UNIT
[Unit]
Description=重启 Atrium 同步服务

[Service]
Type=oneshot
ExecStart=/bin/sh -c 'rm -f $DATA_DIR/sync.reload; systemctl try-restart atrium-syncsd.service'
UNIT

cat > /etc/systemd/system/atrium-archive-reload.path <<UNIT
[Unit]
Description=Atrium 归档服务配置重载

[Path]
PathExists=$DATA_DIR/archive.reload
Unit=atrium-archive-reload.service

[Install]
WantedBy=multi-user.target
UNIT

cat > /etc/systemd/system/atrium-archive-reload.service <<UNIT
[Unit]
Description=重启 Atrium 归档服务

[Service]
Type=oneshot
ExecStart=/bin/sh -c 'rm -f $DATA_DIR/archive.reload; systemctl try-restart atrium-archiver.service'
UNIT

cat > /etc/systemd/system/atrium-archiver.path <<UNIT
[Unit]
Description=Atrium 归档服务开关

[Path]
PathExists=$DATA_DIR/archive.enabled
Unit=atrium-archiver.service

[Install]
WantedBy=multi-user.target
UNIT

cat > /etc/logrotate.d/atrium <<ROTATE
$DATA_DIR/logs/*.log {
    daily
    rotate 14
    compress
    missingok
    notifempty
    copytruncate
    create 0600 atrium atrium
}
ROTATE

systemctl daemon-reload
systemctl enable --now atrium-identityd.service
systemctl enable --now atrium-syncsd.path
systemctl enable --now atrium-archiver.path
systemctl enable --now atrium-sync-reload.path
systemctl enable --now atrium-archive-reload.path

if command -v ufw >/dev/null 2>&1 && ufw status 2>/dev/null | grep -qi active; then
  ufw allow 8443/tcp >/dev/null 2>&1 || true
elif command -v firewall-cmd >/dev/null 2>&1 && firewall-cmd --state >/dev/null 2>&1; then
  firewall-cmd --permanent --add-port=8443/tcp >/dev/null 2>&1 || true
  firewall-cmd --reload >/dev/null 2>&1 || true
fi

cat <<INFO
服务已注册并启动。

首次安装：http://127.0.0.1:8090/
安装完成后管理控制台：https://<域名>/console/
服务：atrium-identityd.service、atrium-syncsd.service、atrium-archiver.service
日志：journalctl -u atrium-identityd.service -f
配置：$CONFIG_DIR/atrium.env（首次安装后生成）
INFO
