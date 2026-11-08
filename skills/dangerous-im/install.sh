#!/usr/bin/env bash
# 安装 dangerous-im Skill 到用户级 skills，并生成 macOS launchd LaunchAgent。
#
# 用法：
#   bash install.sh                              # 默认身份：只安装 + 生成 plist，不启动守护
#   bash install.sh --start                      # 默认身份：安装并启动守护（要求已 login）
#   bash install.sh --profile sora               # 独立身份：安装 + 生成独立 plist，不启动
#   bash install.sh --profile sora --start       # 独立身份：安装并启动独立守护
#   bash install.sh --profile sora --autoreply --start
#                                               # 独立身份：额外装并启动「秒级自动回复」守护
#
# 多个身份各有独立的 LaunchAgent（Label 带后缀）、状态目录与 WS 连接，互不干扰。
# 权威源码在 dangerous-src/skills/dangerous-im/；这里是安装副本。
# 升级 Node 后 node 绝对路径可能变化，重跑本脚本即可。
set -euo pipefail

SRC="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
# 下面两个覆盖只给端到端验收用，避免测试污染正式安装副本与 LaunchAgents。
DEST="${DANGEROUS_AI_SKILL_DEST:-$HOME/.workbuddy/skills/dangerous-im}"
AGENTS="${DANGEROUS_AI_AGENTS:-$HOME/Library/LaunchAgents}"
UID_NUM="$(id -u)"

PROFILE=""
START=0
AUTOREPLY=0
while [ $# -gt 0 ]; do
  case "$1" in
    --start) START=1; shift ;;
    --autoreply) AUTOREPLY=1; shift ;;
    --profile) PROFILE="${2:-}"; shift 2 ;;
    *) echo "未知参数：$1" >&2; exit 1 ;;
  esac
done
PROFILE="$(printf '%s' "$PROFILE" | tr -cd 'A-Za-z0-9._-' | cut -c1-48)"

# DANGEROUS_AI_STATE_BASE 只给端到端验收用，避免测试在正式配置目录里建空目录。
STATE_BASE="${DANGEROUS_AI_STATE_BASE:-$HOME/.config/dangerous-ai}"
if [ -n "$PROFILE" ]; then
  STATE="$STATE_BASE/profiles/$PROFILE"
  LABEL="com.dangerous.im-watch-$PROFILE"
  PROFILE_ENV="    <key>EnvironmentVariables</key>
    <dict>
        <key>DANGEROUS_AI_PROFILE</key>
        <string>$PROFILE</string>
    </dict>
"
else
  STATE="$STATE_BASE"
  LABEL="com.dangerous.im-watch"
  PROFILE_ENV=""
fi
PLIST="$AGENTS/$LABEL.plist"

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
chmod +x "$DEST/scripts/auto-reply.mjs" 2>/dev/null || true
cp "$SRC/install.sh" "$DEST/install.sh"
chmod +x "$DEST/install.sh"

# 用 Node 做占位符替换，避免多行 XML 与含斜杠路径在 sed 里被误解析。
"$NODE_BIN" -e '
const fs = require("fs");
const [tpl, out, nodeBin, script, state, label, env] = process.argv.slice(1);
let s = fs.readFileSync(tpl, "utf8");
for (const [k, v] of Object.entries({
  __NODE__: nodeBin, __SCRIPT__: script, __STATE__: state,
  __LABEL__: label, __PROFILE_ENV__: env,
})) s = s.split(k).join(v);
fs.writeFileSync(out, s);
' "$SRC/launchd/com.dangerous.im-watch.plist.template" "$PLIST" \
  "$NODE_BIN" "$DEST/scripts/dangerous.mjs" "$STATE" "$LABEL" "$PROFILE_ENV"
chmod 644 "$PLIST"
plutil -lint "$PLIST" >/dev/null

# 秒级自动回复器的 LaunchAgent（--autoreply）。独立 Label，与 watch 守护并存。
AR_PLIST=""
AR_LABEL=""
if [ "$AUTOREPLY" -eq 1 ]; then
  if [ -n "$PROFILE" ]; then
    AR_LABEL="com.dangerous.im-autoreply-$PROFILE"
  else
    AR_LABEL="com.dangerous.im-autoreply"
  fi
  AR_PLIST="$AGENTS/$AR_LABEL.plist"
  "$NODE_BIN" -e '
  const fs = require("fs");
  const [tpl, out, nodeBin, script, state, label, env, prof] = process.argv.slice(1);
  let s = fs.readFileSync(tpl, "utf8");
  for (const [k, v] of Object.entries({
    __NODE__: nodeBin, __SCRIPT__: script, __STATE__: state,
    __LABEL__: label, __PROFILE_ENV__: env, __PROFILE_NAME__: prof || "default",
  })) s = s.split(k).join(v);
  fs.writeFileSync(out, s);
  ' "$SRC/launchd/com.dangerous.im-autoreply.plist.template" "$AR_PLIST" \
    "$NODE_BIN" "$DEST/scripts/auto-reply.mjs" "$STATE" "$AR_LABEL" "$PROFILE_ENV" "${PROFILE:-default}"
  chmod 644 "$AR_PLIST"
  plutil -lint "$AR_PLIST" >/dev/null
fi

echo "✓ Skill 已安装到 $DEST"
echo "✓ 身份：${PROFILE:-default}  →  $STATE"
echo "✓ node: $NODE_BIN"
echo "✓ LaunchAgent: $PLIST"
[ -n "$AR_PLIST" ] && echo "✓ 自动回复器 LaunchAgent: $AR_PLIST"

if [ "$START" -eq 1 ]; then
  launchctl bootout "gui/$UID_NUM/$LABEL" 2>/dev/null || true
  launchctl bootstrap "gui/$UID_NUM" "$PLIST"
  launchctl enable "gui/$UID_NUM/$LABEL" 2>/dev/null || true
  echo "✓ 守护已启动。确认："
  if [ -n "$PROFILE" ]; then
    echo "    DANGEROUS_AI_PROFILE=$PROFILE node $DEST/scripts/dangerous.mjs watch-status"
  else
    echo "    node $DEST/scripts/dangerous.mjs watch-status"
  fi
  if [ -n "$AR_PLIST" ]; then
    launchctl bootout "gui/$UID_NUM/$AR_LABEL" 2>/dev/null || true
    launchctl bootstrap "gui/$UID_NUM" "$AR_PLIST"
    launchctl enable "gui/$UID_NUM/$AR_LABEL" 2>/dev/null || true
    echo "✓ 秒级自动回复器已启动。日志：$STATE/autoreply.log"
  fi
  launchctl bootout "gui/$UID_NUM/$LABEL" 2>/dev/null || true
  launchctl bootstrap "gui/$UID_NUM" "$PLIST"
  launchctl enable "gui/$UID_NUM/$LABEL" 2>/dev/null || true
  echo "✓ 守护已启动。确认："
  if [ -n "$PROFILE" ]; then
    echo "    DANGEROUS_AI_PROFILE=$PROFILE node $DEST/scripts/dangerous.mjs watch-status"
  else
    echo "    node $DEST/scripts/dangerous.mjs watch-status"
  fi
else
  if [ -n "$PROFILE" ]; then
    echo "· 未启动守护。完成 bootstrap/login 后执行："
    echo "    bash $DEST/install.sh --profile $PROFILE --start"
  else
    echo "· 未启动守护。完成 login 后执行：bash $DEST/install.sh --start"
  fi
  if [ -n "$AR_PLIST" ]; then
    echo "· 自动回复器 plist 已生成但未启动。执行上面那条命令时加 --autoreply 即可："
    echo "    bash $DEST/install.sh --profile ${PROFILE:-default} --autoreply --start"
  fi
fi
