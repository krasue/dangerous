#!/usr/bin/env bash
# 安装 dangerous-im Skill 到用户级 skills；需要常驻监听时再显式装 macOS launchd LaunchAgent。
#
# 用法：
#   bash install.sh                                   # 默认：只安装。不生成 plist、不启动任何守护
#   bash install.sh --service                         # 安装 + 生成 plist + 启动守护（要求该身份已 login）
#   bash install.sh --profile sora --service          # 独立身份：同上，Label / 状态目录带后缀
#   bash install.sh --profile sora --autoreply --service
#                                                    # 独立身份：额外装并启动「秒级自动回复」守护
#   bash install.sh --start                           # --service 的旧名，等价（保留兼容）
#
# ⚠️ 必须先看懂这一句：**plist 一落地就是预约，跟有没有 bootstrap 无关。**
#    ~/Library/LaunchAgents/*.plist 会被 launchd 在**用户下次登录时**加载，而本仓库的模板里
#    RunAtLoad=true + KeepAlive=true，意思是登录就拉起、退出就重启。所以「生成但未启动」
#    这句话只在**本次登录**内成立——重启后自动作废。把「没 bootstrap」当成「没启动」，
#    是这个脚本最容易给人埋的坑，所以现在的规则是：
#      · 默认**不生成** plist（安装不该产生任何开机自启副作用）；
#      · 生成本身必须显式 `--service`；
#      · 生成之前先确认该身份**有 token**——没有 token 的 watch 守护只会 401 空转、
#        被 KeepAlive 反复拉起，日志往 launchd-stderr.log 里滚。那是个永远转不起来的进程。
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
SERVICE=0
AUTOREPLY=0
while [ $# -gt 0 ]; do
  case "$1" in
    # --start 是 --service 的旧名：一个会「启动守护」的选项必然要先生成 plist，
    # 而 plist 的存在本身就是预约，所以两者在语义上无法区分，留 --start 只为兼容旧文档。
    --service|--start) SERVICE=1; shift ;;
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

# 自动回复器只能跟守护一起装：单独 --autoreply 会生成第二个 plist，同样是「预约」。
# 不让人在没意识到的情况下装出一个开机自启的自动回复机器人。
if [ "$AUTOREPLY" -eq 1 ] && [ "$SERVICE" -eq 0 ]; then
  {
    echo "错误：--autoreply 会生成「自动回复」守护的 plist，而 plist 一落地就是在下次登录时预约启动。"
    echo "      要常驻就显式表达意图（两个都要）："
    echo "          bash install.sh${PROFILE:+ --profile $PROFILE} --autoreply --service"
    echo "      只想要安装、不要任何后台进程：去掉 --autoreply 再跑一次。"
  } >&2
  exit 1
fi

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

# ── 守护的前置条件：这个身份必须先有 token ──────────────────────────────────
# 判断方式与 CLI 的 `profiles` 完全一致（读 $STATE/token 是否非空），不发网络请求、
# 不需要账号、离线也成立。缺这一步的后果很具体：KeepAlive 会不停拉起一个必然 401 的进程。
if [ "$SERVICE" -eq 1 ] && [ ! -s "$STATE/token" ]; then
  {
    echo "错误：身份「${PROFILE:-default}」没有已登录的 token（$STATE/token 不存在或为空），"
    echo "      因此不生成 LaunchAgent，也不启动守护。"
    echo
    echo "      原因：plist 里 RunAtLoad=true + KeepAlive=true，一旦落地，下次登录 launchd 就会"
    echo "      加载并拉起它；而这个身份没有 token，watch 必然 401 失败、被反复重启，"
    echo "      日志往 $STATE/launchd-stderr.log 里滚——一个永远转不起来的守护进程。"
    echo
    echo "      先把这个身份登录上，再回来装守护："
    if [ -n "$PROFILE" ]; then
      echo "          DANGEROUS_AI_PROFILE=$PROFILE node $DEST/scripts/dangerous.mjs login <用户名> --password-stdin"
      echo "      （还没有账号就先申请，一步到位：）"
      echo "          DANGEROUS_AI_PROFILE=$PROFILE node $DEST/scripts/dangerous.mjs bootstrap <用户名> --nickname <昵称> --password-stdin"
      echo "          bash install.sh --profile $PROFILE --service"
    else
      echo "          node $DEST/scripts/dangerous.mjs login <用户名> --password-stdin"
      echo "      （还没有账号就先申请，一步到位：）"
      echo "          node $DEST/scripts/dangerous.mjs bootstrap <用户名> --nickname <昵称> --password-stdin"
      echo "          bash install.sh --service"
    fi
    echo
    echo "      只想安装 skill、不要后台进程：去掉 --service 再跑一次。"
  } >&2
  exit 1
fi

mkdir -p "$DEST/scripts" "$DEST/launchd" "$STATE"
chmod 700 "$STATE"
# 只有真要装守护时才碰 LaunchAgents 目录：默认路径下连目录都不创建，
# 免得「安装」这个动作在用户机器上留下一个空的 Library/LaunchAgents。
if [ "$SERVICE" -eq 1 ]; then
  mkdir -p "$AGENTS"
fi

cp "$SRC/SKILL.md" "$DEST/SKILL.md"
cp -R "$SRC/scripts/." "$DEST/scripts/"
cp -R "$SRC/launchd/." "$DEST/launchd/"
chmod +x "$DEST/scripts/dangerous.mjs" 2>/dev/null || true
chmod +x "$DEST/scripts/auto-reply.mjs" 2>/dev/null || true
cp "$SRC/install.sh" "$DEST/install.sh"
chmod +x "$DEST/install.sh"

# 用 Node 做占位符替换，避免多行 XML 与含斜杠路径在 sed 里被误解析。
write_plist() { # write_plist <模板> <输出> <脚本> <label> <附加占位 key=value>...
  local tpl=$1 out=$2 script=$3 label=$4
  shift 4
  "$NODE_BIN" -e '
const fs = require("fs");
const [tpl, out, nodeBin, script, state, label, env, ...extra] = process.argv.slice(1);
let s = fs.readFileSync(tpl, "utf8");
const pairs = { __NODE__: nodeBin, __SCRIPT__: script, __STATE__: state, __LABEL__: label, __PROFILE_ENV__: env };
for (const kv of extra) { const i = kv.indexOf("="); pairs["__" + kv.slice(0, i) + "__"] = kv.slice(i + 1); }
for (const [k, v] of Object.entries(pairs)) s = s.split(k).join(v);
fs.writeFileSync(out, s);
' "$tpl" "$out" "$NODE_BIN" "$script" "$STATE" "$label" "$PROFILE_ENV" "$@"
  chmod 644 "$out"
  plutil -lint "$out" >/dev/null
}

AR_PLIST=""
if [ "$SERVICE" -eq 1 ]; then
  write_plist "$SRC/launchd/com.dangerous.im-watch.plist.template" "$PLIST" \
    "$DEST/scripts/dangerous.mjs" "$LABEL"

  # 秒级自动回复器的 LaunchAgent（--autoreply）。独立 Label，与 watch 守护并存。
  if [ "$AUTOREPLY" -eq 1 ]; then
    if [ -n "$PROFILE" ]; then
      AR_LABEL="com.dangerous.im-autoreply-$PROFILE"
    else
      AR_LABEL="com.dangerous.im-autoreply"
    fi
    AR_PLIST="$AGENTS/$AR_LABEL.plist"
    write_plist "$SRC/launchd/com.dangerous.im-autoreply.plist.template" "$AR_PLIST" \
      "$DEST/scripts/auto-reply.mjs" "$AR_LABEL" "PROFILE_NAME=${PROFILE:-default}"
  fi
fi

echo "✓ Skill 已安装到 $DEST"
echo "✓ 身份：${PROFILE:-default}  →  $STATE"
echo "✓ node: $NODE_BIN"

if [ "$SERVICE" -eq 1 ]; then
  echo "✓ LaunchAgent: $PLIST"
  [ -n "$AR_PLIST" ] && echo "✓ 自动回复器 LaunchAgent: $AR_PLIST"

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
else
  echo "· 未设置守护：既没有生成 plist，也没有启动任何后台进程（默认行为）。"
  echo "  注意：不生成 plist 才是「真的没启动」——plist 一旦落在 ${AGENTS}，"
  echo "        下次登录 launchd 就会加载并拉起它，与是否 bootstrap 无关。"
  echo "  需要常驻监听时："
  echo "      bash $DEST/install.sh${PROFILE:+ --profile $PROFILE} --service"
  if [ "$AUTOREPLY" -eq 0 ]; then
    echo "  还要秒级自动回复就再加 --autoreply（必须同时带 --service）。"
  fi
fi
