#!/bin/bash
# 在 macOS 上把 DreamBot 的 darwin 二进制打成 .app 目录（Intel / Apple 芯片通用脚本）。
# 用法：tools/build_macos_app.sh <amd64|arm64> [版本号]
set -euo pipefail

ARCH="${1:?usage: build_macos_app.sh <amd64|arm64> [version]}"
VERSION="${2:-v1.2.0}"
case "$ARCH" in
  amd64) NAME="intel" ;;
  arm64) NAME="arm" ;;
  *) echo "arch must be amd64 or arm64" >&2; exit 1 ;;
esac

ROOT="$(cd "$(dirname "$0")/.." && pwd)"
OUT="$ROOT/pkg/DreamBot-macOS-$NAME"
APP="$OUT/DreamBot.app"
BIN="$ROOT/DreamBot-mac-$ARCH.bin"

rm -rf "$OUT"
mkdir -p "$APP/Contents/MacOS" "$APP/Contents/Resources"

cp "$BIN" "$APP/Contents/MacOS/DreamBot"
chmod +x "$APP/Contents/MacOS/DreamBot"

cat > "$APP/Contents/Info.plist" <<PLIST
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
  <key>CFBundleName</key><string>DreamBot</string>
  <key>CFBundleDisplayName</key><string>DreamBot</string>
  <key>CFBundleIdentifier</key><string>site.raterbot.dreambot</string>
  <key>CFBundleVersion</key><string>${VERSION}</string>
  <key>CFBundleShortVersionString</key><string>${VERSION}</string>
  <key>CFBundleExecutable</key><string>DreamBot</string>
  <key>CFBundlePackageType</key><string>APPL</string>
  <key>LSMinimumSystemVersion</key><string>11.0</string>
  <key>LSUIElement</key><false/>
</dict>
</plist>
PLIST

for f in 1-导入主号.command 2-导入子号.command 3-派生钱包.command 4-启动DreamBot.command; do :; done

cat > "$OUT/1-导入主号.command" <<'SH'
#!/bin/bash
cd "$(dirname "$0")"
./DreamBot.app/Contents/MacOS/DreamBot -add master
SH

cat > "$OUT/2-导入子号.command" <<'SH'
#!/bin/bash
cd "$(dirname "$0")"
./DreamBot.app/Contents/MacOS/DreamBot -add member
SH

cat > "$OUT/3-派生钱包.command" <<'SH'
#!/bin/bash
cd "$(dirname "$0")"
./DreamBot.app/Contents/MacOS/DreamBot -add derive
SH

cat > "$OUT/4-启动DreamBot.command" <<'SH'
#!/bin/bash
cd "$(dirname "$0")"
./DreamBot.app/Contents/MacOS/DreamBot
SH

cat > "$OUT/启动说明.txt" <<'TXT'
DreamBot macOS 使用说明

1. 第一次打开会被系统拦（没有做苹果签名）：
   右键 DreamBot.app → 打开 → 再点“打开”。
   如果还不行，打开“终端”，执行：
   xattr -dr com.apple.quarantine ~/Downloads/DreamBot-macOS
   （路径改成你实际解压的位置）

2. 如果 .command 提示没有执行权限，在终端执行一次：
   chmod +x *.command DreamBot.app/Contents/MacOS/*

3. 导入主号：双击 1-导入主号.command
   派生/导入子号：按需用 2 / 3
   启动：双击 DreamBot.app（或 4-启动DreamBot.command）

4. macOS 版界面用系统默认浏览器打开，功能和 Windows 版一致。
TXT

chmod +x "$OUT"/*.command
echo "built $APP"
