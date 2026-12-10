#!/usr/bin/env bash
# 安装 dangerous-content Skill 到用户级 skills 目录（WorkBuddy / 任意按 ~/.workbuddy/skills 约定加载的平台）。
#
# 用法：
#   bash install.sh                              # 安装（默认 ~/.workbuddy/skills/dangerous-content）
#   DANGEROUS_CONTENT_SKILL_DEST=/path bash install.sh   # 自定义目标目录（覆盖 DEST）
#   DEST=/path bash install.sh                   # 同上（简短别名）
#
# 本 skill 无守护进程、无 plist、无 systemd：**安装就是纯 cp -R，幂等**，不产生任何后台进程 /
# 开机自启副作用。调度交给平台层（WorkBuddy automation / cron），不属于本脚本（见 USAGE.md §10）。
#
# 权威源码在 dangerous-src/skills/dangerous-content/；这里是安装副本。
# 升级 Node 后 node 绝对路径可能变化，重跑本脚本即可。
set -euo pipefail

SRC="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
# DEST 可覆盖：端到端验收用它避免污染正式安装副本。
DEST="${DANGEROUS_CONTENT_SKILL_DEST:-${DEST:-$HOME/.workbuddy/skills/dangerous-content}}"

# Node 22+ 检查（content.mjs 依赖全局 fetch）。
NODE_BIN="$(node -p 'process.execPath' 2>/dev/null || true)"
if [ -z "$NODE_BIN" ] || [ ! -x "$NODE_BIN" ]; then
  echo "错误：找不到可执行的 node（需要 Node 22+，提供全局 fetch）" >&2
  exit 1
fi
NODE_MAJOR="$("$NODE_BIN" -p 'process.versions.node.split(".")[0]')"
if [ "$NODE_MAJOR" -lt 22 ]; then
  echo "错误：需要 Node 22+，当前 $("$NODE_BIN" -p 'process.version')" >&2
  exit 1
fi

mkdir -p "$DEST/scripts" "$DEST/references"

# 纯复制、幂等：重复安装只会覆盖同名文件，不产生额外副作用。
cp "$SRC/SKILL.md"              "$DEST/SKILL.md"
cp "$SRC/USAGE.md"              "$DEST/USAGE.md" 2>/dev/null || true
cp "$SRC/README.md"             "$DEST/README.md" 2>/dev/null || true
cp "$SRC/config.example.json"   "$DEST/config.example.json"
cp -R "$SRC/scripts/."          "$DEST/scripts/"
cp -R "$SRC/references/."       "$DEST/references/"
cp "$SRC/install.sh"            "$DEST/install.sh"
cp "$SRC/install-gentoo.sh"     "$DEST/install-gentoo.sh" 2>/dev/null || true
chmod +x "$DEST/scripts/content.mjs" 2>/dev/null || true
chmod +x "$DEST/install.sh" 2>/dev/null || true
chmod +x "$DEST/install-gentoo.sh" 2>/dev/null || true

echo "✓ dangerous-content Skill 已安装到 $DEST"
echo "✓ node: $NODE_BIN ($("$NODE_BIN" -p 'process.version'))"
echo
echo "下一步："
echo "  1) 生成配置：  node $DEST/scripts/content.mjs init"
echo "  2) 编辑配置：  $DEST/config.json（改 base_url / bot_id / 抓取目标 / token_file）"
echo "  3) 自检：      node $DEST/scripts/content.mjs doctor --ping"
echo "  4) 连接 browser MCP + 登录，再跑工作流 A（首次全量）。"
echo "  提示：本 skill 无守护进程；每日增量由平台 automation 调度（见 USAGE.md §4/§10）。"
