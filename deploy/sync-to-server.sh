#!/usr/bin/env bash
# 把一份 release 快照同步到目标服务器，供「以后部署其他服务器」使用。
# 用法: ./deploy/sync-to-server.sh <user@host> <目标目录> [快照目录]
#   快照目录缺省取 releases/CURRENT；回滚时显式传 releases/PREVIOUS 指向的目录。
#
# ⚠️ 不使用 rsync --delete：绝不清除目标机上的旧快照，保住回滚链。
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$ROOT"

TARGET="${1:-}"
DEST="${2:-}"
SNAP="${3:-}"
if [[ -z "$SNAP" && -f releases/CURRENT ]]; then
  SNAP="$(cat releases/CURRENT)"
fi
if [[ -z "$TARGET" || -z "$DEST" || -z "$SNAP" ]]; then
  echo "用法: sync-to-server.sh <user@host> <目标目录> [快照目录]" >&2
  echo "例：sync-to-server.sh pi /opt/dangerous/releases/v0.1.0_20261107_003000" >&2
  exit 1
fi
if [[ ! -d "$SNAP" ]]; then
  echo "快照目录不存在：$SNAP" >&2
  exit 1
fi
if ! command -v rsync >/dev/null 2>&1; then
  echo "本机缺少 rsync" >&2
  exit 1
fi

bash "$ROOT/deploy/verify-release.sh" "$SNAP" >/dev/null
echo "✓ 快照校验通过"

echo "同步 $SNAP → $TARGET:$DEST"
# rsync 不会自动创建多级父目录，首次部署到新服务器时先在目标机建目录。
# ControlMaster 复用连接会在非交互批量传输中带来假状态，显式关闭。
ssh -o ControlMaster=no -o ControlPath=none "$TARGET" "mkdir -p -- $(printf '%q' "$DEST")"
rsync -avz "$SNAP/" "$TARGET:$DEST/"

echo "✓ 已同步。目标机按快照内 DEPLOY.md 完成配置注入、构建与软链切换。"
echo "  凭据请在目标机以环境变量注入，切勿随快照分发。"
echo "  未使用 --delete，目标机旧快照保留，可随时回滚。"
