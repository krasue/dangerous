#!/usr/bin/env bash
# 校验一份 release 快照：文件完整性 + 元信息 + 无凭据泄露。
# 用法: ./deploy/verify-release.sh [快照目录] [--allow-legacy]
#   （缺省取 releases/CURRENT；--allow-legacy 放行 v0.38.5 之前不带产物的旧快照）
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$ROOT"

SNAP=""
ALLOW_LEGACY=0
for arg in "$@"; do
  case "$arg" in
    --allow-legacy)
      ALLOW_LEGACY=1
      ;;
    -*)
      echo "未知参数：${arg}（可用：--allow-legacy）" >&2
      exit 2
      ;;
    *)
      if [[ -n "$SNAP" ]]; then
        echo "只能指定一个快照目录（已指定 ${SNAP}，又来了 ${arg}）" >&2
        exit 2
      fi
      SNAP="$arg"
      ;;
  esac
done
if [[ -z "$SNAP" && -f releases/CURRENT ]]; then
  SNAP="$(cat releases/CURRENT)"
fi
if [[ -z "$SNAP" || ! -d "$SNAP" ]]; then
  echo "用法: verify-release.sh <快照目录> [--allow-legacy]（默认取 releases/CURRENT）" >&2
  exit 1
fi
if [[ ! -f "$SNAP/MANIFEST.json" || ! -f "$SNAP/SHA256SUMS" || ! -f "$SNAP/DEPLOY.md" ]]; then
  echo "快照缺少 MANIFEST.json / SHA256SUMS / DEPLOY.md" >&2
  exit 1
fi

# 自包含检查：只对声明了 dependency_locks 的快照启用，v0.1.x 旧快照仍可校验/回滚。
if grep -q '"dependency_locks"' "$SNAP/MANIFEST.json"; then
  for f in VERSION CHANGELOG.md server/go.mod server/go.sum server/vendor/modules.txt web/package-lock.json; do
    if [[ ! -f "$SNAP/$f" ]]; then
      echo "快照缺少自包含必需文件：$f" >&2
      exit 1
    fi
  done
  MIG_SQL="$(find "$SNAP/server/internal/store/migrations" -maxdepth 1 -type f -name '*.sql' -print -quit 2>/dev/null || true)"
  if [[ -z "$MIG_SQL" ]]; then
    echo "快照缺少数据库迁移 SQL" >&2
    exit 1
  fi

  # ── 可运行产物（v0.38.5）─────────────────────────────────────────
  # 「自包含」不只是源码齐：目标机上经常没有 node、也没有 Go，光有源码等于
  # 跑不起来。切软链之前必须能回答「这台机器有没有东西可跑」。
  #
  # 🔴 用 -f 判文件而不是判目录：`web/dist/` 存在但里面是空的（构建失败留下的
  #    空目录）同样跑不起来，而目录检查会放行。index.html 是那份产物的锚点。
  #
  # 🔴 二进制认两种名字：`bin/dangerous-server-<arch>`（v0.38.5 起的发布产物）
  #    和 `bin/dangerous-server`（历史快照里的名字，也正是 systemd 的
  #    ExecStart 实际指向的那个）。只认带后缀的会把「上一次回滚到 v0.38.4」
  #    判成不可用 —— 而回滚发生在故障现场，最不能要求人临时想起 --allow-legacy。
  MISSING_ARTIFACTS=""
  for arch in arm64 amd64; do
    if [[ ! -f "$SNAP/bin/dangerous-server-${arch}" && ! -f "$SNAP/bin/dangerous-server" ]]; then
      MISSING_ARTIFACTS="${MISSING_ARTIFACTS} bin/dangerous-server-${arch}"
    fi
  done
  if [[ ! -f "$SNAP/web/dist/index.html" ]]; then
    MISSING_ARTIFACTS="${MISSING_ARTIFACTS} web/dist/index.html"
  fi
  if [[ -n "$MISSING_ARTIFACTS" ]]; then
    if [[ "$ALLOW_LEGACY" == "1" ]]; then
      echo "⚠ 快照缺少可运行产物（--allow-legacy 已放行）：${MISSING_ARTIFACTS}" >&2
      echo "  这份快照切上去之前必须在目标机自行构建（见 DEPLOY.md 第 4 步）" >&2
    else
      echo "快照缺少可运行产物：${MISSING_ARTIFACTS}" >&2
      echo "  （接受 bin/dangerous-server-<arch>，也接受不带架构后缀的 bin/dangerous-server）" >&2
      echo "  这类快照不能直接切换（会白屏 / 起不来）。" >&2
      echo "  v0.38.5 之前的旧快照可加 --allow-legacy 放行：" >&2
      echo "    ./deploy/verify-release.sh \"$SNAP\" --allow-legacy" >&2
      exit 1
    fi
  fi
fi

(
  cd "$SNAP"
  if command -v sha256sum >/dev/null 2>&1; then
    sha256sum -c SHA256SUMS
  else
    shasum -a 256 -c SHA256SUMS
  fi
) >/dev/null

LEAK="$(find "$SNAP" -type f \( \
  -name '.env' -o -name '*.env' -o -name '*.key' -o -name '*.pem' -o -name '*.p12' \
  \) ! -name '*.example' -print)"
if [[ -n "$LEAK" ]]; then
  echo "⚠️ 快照含疑似凭据文件，禁止部署：" >&2
  echo "$LEAK" >&2
  exit 1
fi

echo "✓ 校验通过：$SNAP"
grep -E '"(version|tag|commit|created_at)"' "$SNAP/MANIFEST.json" || true
