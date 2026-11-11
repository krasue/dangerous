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

# ── 建无后缀软链 ─────────────────────────────────────────────────────
# systemd 的 ExecStart 是 `bin/dangerous-server`（不带架构后缀，见
# deploy/config/dangerous.service.example），而 v0.38.5 起的快照里放的是
# `bin/dangerous-server-<arch>` —— 两者之间差一条软链。
# 这条软链以前写在 DEPLOY.md 里让人手工执行，结果就是「忘了 → systemd 起不来，
# 报的却是文件不存在的错」。同步完就顺手建好，别留给人记。
#
# 老快照里可能已经是实体文件 dangerous-server：那是上一版的二进制，保持不动。
ssh -o ControlMaster=no -o ControlPath=none "$TARGET" "
  set -e
  cd $(printf '%q' "$DEST")/bin 2>/dev/null || exit 0
  arch=\$(uname -m)
  case \"\$arch\" in
    arm64 | aarch64) arch=arm64 ;;
    x86_64 | amd64) arch=amd64 ;;
  esac
  if [ -f dangerous-server-\$arch ]; then
    ln -sfn dangerous-server-\$arch dangerous-server
    echo \"✓ bin/dangerous-server -> dangerous-server-\$arch\"
  elif [ -f dangerous-server ]; then
    echo \"· bin/dangerous-server 已是实体文件（旧快照），未改动\"
  else
    echo \"⚠ bin/ 下既没有 dangerous-server-\$arch 也没有 dangerous-server\" >&2
    echo \"  该快照需在目标机自行构建（见快照内 DEPLOY.md 第 4 步）\" >&2
  fi
"

echo "✓ 已同步。目标机按快照内 DEPLOY.md 完成配置注入与软链切换。"
echo "  凭据请在目标机以环境变量注入，切勿随快照分发。"
echo "  未使用 --delete，目标机旧快照保留，可随时回滚。"
