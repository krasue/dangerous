#!/usr/bin/env bash
# 交叉编译两台机器（树莓派 arm64 / 阿里云 amd64）的服务端二进制，
# 并把「这一版到底是哪一版」编进二进制（v0.44.0）。
#
# 用法: ./deploy/build-backend.sh [vX.Y.Z]
#   缺省读仓库内的 VERSION 文件。产物落 build/<version>/dangerous-server-<arch>，
#   build/ 在 .gitignore 里，不随快照分发（make-release.sh 会把它们装进快照）。
#
# ── 为什么这个脚本必须存在 ────────────────────────────────────────────
# 在此之前，「交叉编译」是一段**只在人脑和 shell 历史里**存在的命令：两条
# `CGO_ENABLED=0 GOOS=linux GOARCH=... go build` 打出来的二进制**没有注入任何
# 版本信息**。于是 /api/v1/version 的 version 字段只能来自 DANGEROUS_VERSION
# 环境变量 —— 它能证明「server.env 改了」，**不能证明「二进制换了」**。
#
# v0.44.0 起这个区别会咬人：客户端会拿服务端版本和前端内联的 __APP_VERSION__
# 比对，不一致就弹「有新版本，点此刷新」；而用户点刷新拿到的还是同一份 JS，
# 横幅永远消不掉。错配的唯一来源就是「二进制与 server.env 不是同一次发布」。
#
# 所以：**版本必须编进二进制**（-X ...httpapi.buildVersion），部署自检
# （deploy/check-live.sh 第 4b 条）再拿它和 env 对一遍。这条链一旦断掉，
# 错配就只能等用户投诉才被发现。
#
# ── 两个 -X 的语义 ───────────────────────────────────────────────
#   buildVersion —— 编译期版本。**唯一来源是 VERSION 文件**（不是参数默认值，
#                   也不是环境变量）：它是这次发布的真相。
#   buildTime    —— 构建时刻（RFC3339，UTC）。为空时 /api/v1/version 会退回
#                   「进程启动时刻」，那会让每次重启看起来都像换了一版。
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$ROOT"

VERSION="${1:-}"
if [[ -z "$VERSION" ]]; then
  if [[ ! -f VERSION ]]; then
    echo "没有 VERSION 文件，也没给版本号参数" >&2
    exit 1
  fi
  VERSION="$(tr -d '[:space:]' < VERSION)"
fi
if [[ ! "$VERSION" =~ ^v[0-9]+\.[0-9]+\.[0-9]+$ ]]; then
  echo "版本号须为 vX.Y.Z，实际：'$VERSION'" >&2
  exit 1
fi

# -X 的目标必须是「模块路径/包路径.变量名」。写错（比如少个 internal）不会报错，
# 只会静默不注入 —— 于是二进制里 build_version 永远是空串，自检那一项永远跳过。
# 下面会**验证注入结果**，不靠人眼核对。
#
# -s -w 与历史产物保持一致：已发布的 v0.43.0 二进制是 14.1MB（strip 过），
# 不 strip 是 20.4MB。树莓派走 cpolar 隧道的上行很窄，为了省那点调试符号
# 让每次发布多传 6MB 不划算。Go 的 panic 栈回溯靠 pclntab，strip 之后照常可读。
LDFLAGS="-s -w -X github.com/qclaw/dangerous/internal/httpapi.buildVersion=${VERSION}"
LDFLAGS="${LDFLAGS} -X github.com/qclaw/dangerous/internal/httpapi.buildTime=$(date -u +%Y-%m-%dT%H:%M:%SZ)"

if ! command -v go >/dev/null 2>&1; then
  echo "找不到 go 工具链（PATH 里没有）；本脚本必须在有 Go 的机器上跑" >&2
  exit 1
fi

OUT_DIR="build/${VERSION}"
mkdir -p "$OUT_DIR"

echo "版本：${VERSION}"
echo "产物：${OUT_DIR}/dangerous-server-<arch>"
echo

for ARCH in arm64 amd64; do
  OUT="${OUT_DIR}/dangerous-server-${ARCH}"
  echo "── 编译 linux/${ARCH} ──"
  (
    cd server
    CGO_ENABLED=0 GOOS=linux GOARCH="$ARCH" \
      go build -mod=vendor -trimpath \
      -ldflags "$LDFLAGS" \
      -o "../${OUT}" ./cmd/dangerous-server
  )
  if [[ ! -f "$OUT" ]]; then
    echo "🔴 编译没有产出 ${OUT}" >&2
    exit 1
  fi
  # 🔴 注入验证：字符串必须真的在二进制里。做不到这一点时，-X 写错了路径
  #    也照样「构建成功」，而后果是线上 build_version 恒为空、自检恒跳过。
  if ! grep -aqF "$VERSION" "$OUT"; then
    echo "🔴 ${OUT} 里找不到版本串 ${VERSION} —— -X 注入没生效（检查包路径是否写错）" >&2
    exit 1
  fi
  printf '   ✓ %s（%s）\n' "$OUT" "$(du -h "$OUT" | cut -f1 | tr -d ' ')"
done

echo
echo "✓ 两个架构都已构建并注入 buildVersion=${VERSION}"
echo "  下一步：./deploy/make-release.sh ${VERSION}"
echo "  部署后核对：./deploy/check-live.sh   # 第 4b 条比对 env 与二进制里的版本"
