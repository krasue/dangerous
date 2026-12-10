#!/usr/bin/env bash
# 安装 dangerous-content Skill 到 CodeBuddy / Gentoo OpenRC 环境。
#
# 用法：
#   bash install-gentoo.sh                                       # 安装到 ~/.codebuddy/skills/dangerous-content
#   DANGEROUS_CONTENT_SKILL_DEST=/path bash install-gentoo.sh    # 自定义目标目录
#   DEST=/path bash install-gentoo.sh                            # 同上（简短别名）
#
# 与 WorkBuddy 版（install.sh）的唯一差异是**默认目标目录**：
#   - WorkBuddy → ~/.workbuddy/skills/
#   - CodeBuddy → ~/.codebuddy/skills/
# 同一份 SKILL.md 两平台共用，正文不含任何平台专有 API。
#
# 本 skill 无守护进程、无 OpenRC service、无 cron 安装：**安装就是纯 cp -R，幂等**。
# 调度层差异：CodeBuddy/Gentoo 侧用 OpenRC + cron 做每日增量（见 USAGE.md §10），
# 但那属于平台调度配置，不是 skill 的一部分，本脚本不安装/修改任何 cron 或 OpenRC 服务。
#
# 权威源码在 dangerous-src/skills/dangerous-content/；这里是安装副本。
set -euo pipefail

SRC="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
DEST="${DANGEROUS_CONTENT_SKILL_DEST:-${DEST:-$HOME/.codebuddy/skills/dangerous-content}}"

# Node 22+ 检查（content.mjs 依赖全局 fetch）。
NODE_BIN="$(node -p 'process.execPath' 2>/dev/null || true)"
if [ -z "$NODE_BIN" ] || [ ! -x "$NODE_BIN" ]; then
  echo "错误：找不到可执行的 node（需要 Node 22+，提供全局 fetch）" >&2
  echo "      Gentoo 可用：emerge -av nodejs 或 nvm install 22" >&2
  exit 1
fi
NODE_MAJOR="$("$NODE_BIN" -p 'process.versions.node.split(".")[0]')"
if [ "$NODE_MAJOR" -lt 22 ]; then
  echo "错误：需要 Node 22+，当前 $("$NODE_BIN" -p 'process.version')（Gentoo 请升级 nodejs）" >&2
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
cp "$SRC/install.sh"            "$DEST/install.sh" 2>/dev/null || true
cp "$SRC/install-gentoo.sh"     "$DEST/install-gentoo.sh"
chmod +x "$DEST/scripts/content.mjs" 2>/dev/null || true
chmod +x "$DEST/install.sh" 2>/dev/null || true
chmod +x "$DEST/install-gentoo.sh" 2>/dev/null || true

echo "✓ dangerous-content Skill 已安装到 $DEST（CodeBuddy / Gentoo OpenRC 约定路径）"
echo "✓ node: $NODE_BIN ($("$NODE_BIN" -p 'process.version'))"
echo
echo "下一步："
echo "  1) 生成配置：  node $DEST/scripts/content.mjs init"
echo "  2) 编辑配置：  $DEST/config.json（改 base_url / bot_id / 抓取目标 / token_file）"
echo "  3) 自检：      node $DEST/scripts/content.mjs doctor --ping"
echo "  4) 连接 browser MCP + 登录，再跑工作流 A（首次全量）。"
echo "  提示：每日增量请用 cron（本 skill 不装 OpenRC 服务、不碰 cron），示例见 USAGE.md §10。"
