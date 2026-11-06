#!/usr/bin/env bash
# 回滚到上一个已发布版本。
# 默认 dry-run：只展示状态与建议命令，不改 Git 工作区、不碰服务器。
# 加 --switch 才交换本机 CURRENT/PREVIOUS 指针。
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$ROOT"

CUR="$(cat releases/CURRENT 2>/dev/null || true)"
PREV="$(cat releases/PREVIOUS 2>/dev/null || true)"

echo "当前版本  : ${CUR:-（未发布）}"
echo "上一版本  : ${PREV:-（无，基线）}"
echo

if [[ -z "$PREV" ]]; then
  echo "没有上一版可回滚。发布第二个版本后，PREVIOUS 才会指向本版快照。" >&2
  exit 1
fi

# 回滚前必须确认上一快照完好
bash "$ROOT/deploy/verify-release.sh" "$PREV" >/dev/null
echo "✓ 上一版快照完整性校验通过"
echo

PREV_TAG="$(basename "$PREV" | sed -E 's/_[0-9]{8}_[0-9]{6}$//')"

if [[ "${1:-}" == "--switch" ]]; then
  printf '%s\n' "$PREV" > releases/CURRENT
  printf '%s\n' "$CUR" > releases/PREVIOUS
  echo "✓ 已交换 CURRENT/PREVIOUS（仅本机指针）"
  echo "  CURRENT  = $(cat releases/CURRENT)"
  echo "  PREVIOUS = $(cat releases/PREVIOUS)"
  echo "  代码工作区未改动；正式回退请另走 ROLLBACK.md 路径 A。"
  exit 0
fi

echo "── dry-run，以下命令可自行执行 ──────────────────────────"
echo "# 路径 A · 代码回到上一 tag（detached HEAD）"
echo "git checkout $PREV_TAG"
echo
echo "# 路径 B · 服务器切回上一份快照（最常用）"
echo "./deploy/sync-to-server.sh user@host /opt/dangerous/releases/$(basename "$PREV") \"$PREV\""
echo "ssh user@host 'ln -sfn /opt/dangerous/releases/$(basename "$PREV") /opt/dangerous/current && sudo systemctl restart dangerous'"
echo
echo "# 路径 C · 只切本机指针"
echo "./deploy/rollback.sh --switch"
echo
echo "⚠️ 数据层不可自动降级，见 ROLLBACK.md「数据层」一节。"
