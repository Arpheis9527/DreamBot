#!/bin/bash
# 服务器端自动更新：检查 GitHub 最新 Release，校验 sha256，替换 /opt/dreambot/DreamBot 并重启服务。
# 建议用 cron 每天凌晨跑一次：0 4 * * * /opt/dreambot/update-server.sh >> /var/log/dreambot-update.log 2>&1
set -euo pipefail

BASE="https://raterbot.site/dreambot"
APP="/opt/dreambot/DreamBot"
SVC="dreambot"

TMP="$(mktemp -d)"
trap 'rm -rf "$TMP"' EXIT

curl -fsSL "$BASE/latest.json" -o "$TMP/latest.json"
read -r FILE SHA < <(python3 - "$TMP/latest.json" <<'PY'
import json, sys
d = json.load(open(sys.argv[1]))
linux = d["linux"]
print(linux["file"], linux["sha256"])
PY
)

if [ -f "$APP" ] && command -v sha256sum >/dev/null 2>&1; then
  echo "checking update: $FILE"
fi

curl -fsSL "$BASE/$FILE" -o "$TMP/$FILE"
echo "$SHA  $TMP/$FILE" | sha256sum -c -
tar -xzf "$TMP/$FILE" -C "$TMP"
NEW="$TMP/DreamBot-Linux-amd64"
[ -f "$NEW" ] || { echo "archive does not contain DreamBot-Linux-amd64" >&2; exit 1; }

if [ -f "$APP" ] && cmp -s "$NEW" "$APP"; then
  echo "already latest"
  exit 0
fi

systemctl stop "$SVC" 2>/dev/null || true
install -m 0755 "$NEW" "$APP"
systemctl start "$SVC"
echo "updated $(date '+%F %T') -> $FILE"
