#!/bin/bash
# DreamBot 服务器端一键安装（systemd）。适用于 Debian/Ubuntu 等。
# 用法：
#   sudo ./install-server.sh /path/to/DreamBot-Linux-amd64.zip包解压后的二进制
#   sudo ./install-server.sh DreamBot-Linux-amd64
set -euo pipefail

BIN_SRC="${1:-}"
if [ -z "$BIN_SRC" ] || [ ! -f "$BIN_SRC" ]; then
  echo "用法: sudo ./install-server.sh <DreamBot-Linux-amd64 二进制路径>" >&2
  exit 1
fi

APP_DIR=/opt/dreambot
DATA_DIR=/var/lib/dreambot
SVC_USER=dreambot
DAILY_AT="${DAILY_AT:-01:00}"

id -u "$SVC_USER" >/dev/null 2>&1 || useradd --system --home "$DATA_DIR" --shell /usr/sbin/nologin "$SVC_USER"

mkdir -p "$APP_DIR" "$DATA_DIR"
install -m 0755 "$BIN_SRC" "$APP_DIR/DreamBot"
chown -R "$SVC_USER:$SVC_USER" "$APP_DIR" "$DATA_DIR"
chmod 0700 "$DATA_DIR"

PW_FILE="$APP_DIR/password"
if [ ! -f "$PW_FILE" ]; then
  echo "请设置密钥库解锁口令（至少 8 位，输入不回显）："
  read -r -s PW
  echo
  printf '%s' "$PW" > "$PW_FILE"
  chmod 0400 "$PW_FILE"
  chown root:root "$PW_FILE"
  unset PW
else
  echo "已存在口令文件 $PW_FILE，保留不变"
fi

KEYS_FILE="$(find "$DATA_DIR/data" -name keys.json -type f 2>/dev/null | sort | head -1 || true)"
if [ -z "$KEYS_FILE" ]; then
  KEYS_FILE="$DATA_DIR/data/keys.json"
fi
echo "使用密钥文件：$KEYS_FILE"

cat > /etc/systemd/system/dreambot.service <<UNIT
[Unit]
Description=DreamBot server (auto daily)
After=network-online.target
Wants=network-online.target

[Service]
Type=simple
User=$SVC_USER
Group=$SVC_USER
WorkingDirectory=$DATA_DIR
ExecStart=$APP_DIR/DreamBot -server -keys $KEYS_FILE -password-file $PW_FILE -daily-at $DAILY_AT -idle-lock 0
Restart=always
RestartSec=10
LimitNOFILE=65535
NoNewPrivileges=true
PrivateTmp=true
ProtectSystem=full
ReadWritePaths=$DATA_DIR

[Install]
WantedBy=multi-user.target
UNIT

systemctl daemon-reload
systemctl enable --now dreambot.service
sleep 2
systemctl --no-pager --full status dreambot.service || true
echo
echo "安装完成。数据目录：$DATA_DIR；服务：systemctl status dreambot"
echo "注意：第一次需要把账号组数据放到 $DATA_DIR/data（或先本地导号后拷贝），并在数据目录里放好 keys.json。"
