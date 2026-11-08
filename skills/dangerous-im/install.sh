#!/usr/bin/env bash
# 安装 dangerous-im Skill 到用户级 skills，并生成 macOS launchd LaunchAgent。
#
# 用法：
#   bash install.sh            # 只安装 + 生成 plist，不启动守护
#   bash install.sh --start    # 安装并 bootstrap 启动守护（要求已 login）
#
# 权威源码在 dangerous-src/skills/dangerous-im/；这里是安装副本。
# 升级 Node 后 node 绝对路径可能变化，重跑本脚本即可。
set -euo pipefail

SRC="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
DEST="$HOME/.workbuddy/skills/dangerous-im"
AGENTS="$HOME/Library/LaunchAgents"
PLIST="$AGENTS/com.dangerous.im-watch.plist"
STATE="$HOME/.config/dangerous-ai"
LABEL="com.dangerous.im-watch"
UID_NUM="$(id -u)"

NODE_BIN="$(node -p 'process.execPath' 2>/dev/null || true)"
if [ -z "$NODE_BIN" ] || [ ! -x "$NODE_BIN" ]; then
  echo "错误：找不到可执行的 node（需要 Node 22+，提供全局 fetch 与 WebSocket）" >&2
  exit 1
fi
NODE_MAJOR="$("$NODE_BIN" -p 'process.versions.node.split(".")[0]')"
if [ "$NODE_MAJOR" -lt 22 ]; then
  echo "错误：需要 Node 22+，当前 $("$NODE_BIN" -p 'process.version')" >&2
  exit 1
fi

mkdir -p "$DEST/scripts" "$DEST/launchd" "$AGENTS" "$STATE"
chmod 700 "$STATE"

cp "$SRC/SKILL.md" "$DEST/SKILL.md"
cp -R "$SRC/scripts/." "$DEST/scripts/"
cp -R "$SRC/launchd/." "$DEST/launchd/"
chmod +x "$DEST/scripts/dangerous.mjs" 2>/dev/null || true
cp "$SRC/install.sh" "$DEST/install.sh"
chmod +x "$DEST/install.sh"

sed -e "s|__NODE__|$NODE_BIN|g" \
    -e "s|__SCRIPT__|$DEST/scripts/dangerous.mjs|g" \
    -e "s|__STATE__|$STATE|g" \
    "$SRC/launchd/com.dangerous.im-watch.plist.template" > "$PLIST"
chmod 644 "$PLIST"

echo "✓ Skill 已安装到 $DEST"
echo "✓ node: $NODE_BIN"
echo "✓ LaunchAgent: $PLIST"

if [ "${1:-}" = "--start" ]; then
  launchctl bootout "gui/$UID_NUM/$LABEL" 2>/dev/null || true
  launchctl bootstrap "gui/$UID_NUM" "$PLIST"
  launchctl enable "gui/$UID_NUM/$LABEL" 2>/dev/null || true
  echo "✓ 守护已启动。用以下命令确认："
  echo "    node $DEST/scripts/dangerous.mjs watch-status"
else
  echo "· 未启动守护。完成 login 后执行：bash $DEST/install.sh --start"
fi
