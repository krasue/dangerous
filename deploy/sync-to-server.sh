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

# ── /dl/ 静态物料镜像 ────────────────────────────────────────────────
# 🔴 为什么同步时必须做（v0.46.0 上线当天真事故，2026-11-13）：
#    nginx 只把 /api/、/healthz、/readyz 代理给后端，其余全落进
#    `location / { try_files $uri $uri/ /index.html; }`。n0 上缺 `location ^~ /dl/`
#    这一段，于是 /dl/latest.json 被 try_files 兜到 index.html ——
#    **状态码 200、Content-Type 是 text/html**，客户端把整页 HTML 当版本清单解析，
#    解析失败后静默降级，用户看到「暂时取不到下载地址」，而后端日志里一条请求都没有
#    （请求根本没到后端）。症状与「这个功能根本没做」完全同形。
#
#    根治是给 nginx 加 `location ^~ /dl/`（模板见 deploy/config/nginx.pi-dev.conf），
#    但那要 root 改 /etc/nginx 再 reload。这里在同步时就把分发目录镜像进**这份快照**的
#    web/dist/dl/：切 current 之后 nginx 直接静态命中，不依赖任何 root 操作，
#    也不会因为下一次切版本而丢（镜像写在快照里，跟着快照走）。
#
# 拿不到 APK 目录不判红：首次部署时 env 还没配、或这台机器本就不承担分发，都是正常情况。
ssh -o ControlMaster=no -o ControlPath=none "$TARGET" "
  set -u
  dest=$(printf '%q' "$DEST")
  apk_dir=''
  for f in \"\$HOME/.config/dangerous/server.env\" /etc/dangerous/server.env; do
    [ -r \"\$f\" ] || continue
    v=\$(sed -n 's/^DANGEROUS_APK_DIR=//p' \"\$f\" | tail -1)
    if [ -n \"\$v\" ]; then apk_dir=\"\$v\"; break; fi
  done
  if [ -z \"\$apk_dir\" ] || [ ! -d \"\$apk_dir\" ]; then
    echo '· 未找到 APK 分发目录（首次部署 / 本机不分发），跳过 /dl/ 静态镜像'
    exit 0
  fi
  if [ ! -d \"\$dest/web/dist\" ]; then
    echo '· 该快照没有 web/dist（第 2 条自检会报红），跳过 /dl/ 软链'
    exit 0
  fi
  # 🔴 用**软链**而不是复制，两个理由都是判据级的：
  #   1. 一份真源。复制出来的副本会在下次发版后与 DANGEROUS_APK_DIR 分叉，
  #      那时「清单说 4600、目录里是 4700」这种错配只能靠人眼发现。
  #   2. \`check-frontend-version.sh\` 用 \`find -type f\` 比对 public/ 与 dist/ 的
  #      路径集合，而 find 默认**不跟随**软链 —— 软链不会进清单，因此不会把
  #      「dist 里多了个构建产物之外的目录」误报成「改了源没重建」。
  #      复制成实体目录则会直接让那条判据红。
  ln -sfn \"\$apk_dir\" \"\$dest/web/dist/dl\"
  n=\$(find \"\$apk_dir\" -maxdepth 1 -type f | wc -l | tr -d ' ')
  echo \"✓ /dl/ 软链：web/dist/dl -> \$apk_dir（\${n} 个文件）\"
"

echo "✓ 已同步。目标机按快照内 DEPLOY.md 完成配置注入与软链切换。"
echo "  凭据请在目标机以环境变量注入，切勿随快照分发。"
echo "  未使用 --delete，目标机旧快照保留，可随时回滚。"
