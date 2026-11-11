#!/usr/bin/env bash
# 三处版本号互校：VERSION 文件 / 前端构建常量 / 后端二进制的 vcs 信息。
#
# 用法: ./deploy/check-version.sh [快照目录]
#   缺省先取 /opt/dangerous/current（服务器上的用法），再退回 releases/CURRENT。
#
# ── 为什么需要这个脚本 ─────────────────────────────────────────────
# 一次真发布里最容易出、也最难当场看出来的错是「三处版本不一致」：
#   · 忘了 npm run build，前端还是上一版的 dist → 页面底部印着旧版本号；
#   · 二进制是从别的目录 cp 过来的，或者构建时工作区有未提交改动
#     （vcs.modified=true）→ 线上跑的代码和 tag 对不上；
#   · VERSION 已 bump，但前端/后端没重新构建。
# 三种情况编译都通过、服务都能起来、健康检查都 200，只有「版本号」不一样。
# 所以把它做成一条可以无人值守跑的断言：对不上就红。
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"

DIR="${1:-}"
if [[ -z "$DIR" ]]; then
  if [[ -d /opt/dangerous/current ]]; then
    DIR="/opt/dangerous/current"
  elif [[ -f "$ROOT/releases/CURRENT" ]]; then
    # releases/CURRENT 里存的是相对仓库根的路径。
    REL="$(cat "$ROOT/releases/CURRENT")"
    if [[ "$REL" = /* ]]; then
      DIR="$REL"
    else
      DIR="$ROOT/$REL"
    fi
  fi
fi
if [[ -z "$DIR" || ! -d "$DIR" ]]; then
  echo "用法: check-version.sh <快照目录>（默认取 /opt/dangerous/current 或 releases/CURRENT）" >&2
  exit 2
fi

FAIL=0
ok() { echo "✓ $*"; }
bad() {
  echo "✗ $*" >&2
  FAIL=1
}
inf() { echo "  $*"; }

echo "检查目录：$DIR"
echo

# ── 1. VERSION 文件 ─────────────────────────────────────────────
if [[ ! -f "$DIR/VERSION" ]]; then
  bad "缺少 $DIR/VERSION —— 无法确定这份快照自称是哪个版本"
  echo
  echo "结论：✗ 无法核对"
  exit 1
fi
VERSION="$(tr -d '[:space:]' < "$DIR/VERSION")"
if [[ ! "$VERSION" =~ ^v[0-9]+\.[0-9]+\.[0-9]+$ ]]; then
  bad "VERSION 内容不是 vX.Y.Z：'$VERSION'"
else
  ok "VERSION 文件：$VERSION"
fi

# ── 2. 前端构建常量 ────────────────────────────────────────────
#
# vite 的 define 把 VERSION 直接内联成字符串字面量（`__APP_VERSION__`），
# 所以打包产物里一定有 "vX.Y.Z" 这个串。找不到就说明 dist 是旧的，
# 或者根本没构建。
DIST_DIR="$DIR/web/dist"
if [[ ! -d "$DIST_DIR" ]]; then
  bad "缺少前端产物目录 ${DIST_DIR}（没构建，或快照不自包含）"
else
  JS_COUNT=0
  HIT=""
  # 只扫 assets 下的 js：sw.js / manifest.json 里没有版本号，扫它们只会误报。
  for f in "$DIST_DIR"/assets/*.js; do
    [[ -f "$f" ]] || continue
    JS_COUNT=$((JS_COUNT + 1))
    if [[ -z "$HIT" ]] && grep -qF "\"$VERSION\"" "$f" 2>/dev/null; then
      HIT="$f"
    fi
  done
  if [[ "$JS_COUNT" -eq 0 ]]; then
    bad "$DIST_DIR/assets 下没有任何 .js —— 产物是空的（构建失败会留下空目录）"
  elif [[ -n "$HIT" ]]; then
    ok "前端产物含版本常量 ${VERSION}（$(basename "$HIT")）"
  else
    bad "前端产物里找不到 $VERSION —— dist 是旧的，或有其他版本的产物混进来"
    # 把产物里真实出现的版本号列出来，省得人再去 grep 一遍。
    FOUND="$(grep -ohE 'v[0-9]+\.[0-9]+\.[0-9]+' "$DIST_DIR"/assets/*.js 2>/dev/null \
      | LC_ALL=C sort -u | tr '\n' ' ' || true)"
    if [[ -n "$FOUND" ]]; then
      inf "产物中出现的版本号：$FOUND"
    else
      inf "产物里一个 vX.Y.Z 形式的字符串都没有（__APP_VERSION__ 可能没注入）"
    fi
  fi
fi

# ── 3. 后端二进制的 vcs 信息 ───────────────────────────────────
#
# `go version -m` 读的是二进制里嵌的构建信息。Go 在 git 工作区内构建时默认
# 写入 vcs.revision / vcs.modified，这是「线上二进制到底对应哪个提交」的
# 唯一证据 —— 比任何文件名都可靠。
MANIFEST_COMMIT=""
if [[ -f "$DIR/MANIFEST.json" ]]; then
  MANIFEST_COMMIT="$(sed -n 's/.*"commit"[[:space:]]*:[[:space:]]*"\([^"]*\)".*/\1/p' \
    "$DIR/MANIFEST.json" | head -1)"
fi
if [[ -n "$MANIFEST_COMMIT" ]]; then
  inf "MANIFEST 声明的提交：$MANIFEST_COMMIT"
fi

BINS=0
for bin in "$DIR"/bin/dangerous-server-*; do
  [[ -f "$bin" ]] || continue
  BINS=$((BINS + 1))
  NAME="$(basename "$bin")"

  # 🔴 没有 Go 时必须**明确报红**，绝不能静默通过。
  # 「本机没装 Go 所以跳过」在无人值守的验收里等价于「这一项永远绿灯」，
  # 而它保护的恰恰是最要紧的那件事：线上跑的是不是 tag 里那份代码。
  if ! command -v go >/dev/null 2>&1; then
    bad "本机没有 Go 工具链，无法读取 $NAME 的 vcs 信息"
    inf "请在有 Go 的机器上执行本脚本，或手动运行：go version -m \"$bin\" | grep 'vcs\\.'"
    continue
  fi

  if ! GO_VERSION_M="$(go version -m "$bin" 2>/dev/null)"; then
    bad "go version -m 读不了 ${NAME}（不是 Go 二进制？还是文件损坏？）"
    continue
  fi
  REVISION="$(printf '%s\n' "$GO_VERSION_M" | sed -n 's/.*vcs\.revision=\([^[:space:]]*\).*/\1/p' | head -1)"
  MODIFIED="$(printf '%s\n' "$GO_VERSION_M" | sed -n 's/.*vcs\.modified=\([^[:space:]]*\).*/\1/p' | head -1)"

  if [[ -z "$REVISION" ]]; then
    bad "$NAME 里没有 vcs.revision —— 它不是在 git 工作区里构建的（go build 时 -buildvcs=false？），无法核对来源"
    continue
  fi
  if [[ "$MODIFIED" == "true" ]]; then
    bad "$NAME 是**脏工作区**构建的（vcs.modified=true），线上代码与 tag 不一致"
    inf "重新在干净的 tag 上构建：git stash / git checkout <tag> 后 go build"
  else
    ok "$NAME 构建自干净的提交 ${REVISION:0:12}（vcs.modified=false）"
  fi
  # MANIFEST 里的 commit 在 make-release.sh 里是 `git rev-parse --short HEAD`，
  # 短哈希，所以只比前缀。
  if [[ -n "$MANIFEST_COMMIT" ]]; then
    case "$REVISION" in
      "$MANIFEST_COMMIT"*) : ;;
      *)
        bad "$NAME 的提交 $REVISION 与 MANIFEST 声明的 $MANIFEST_COMMIT 不一致"
        ;;
    esac
  fi
done
if [[ "$BINS" -eq 0 ]]; then
  bad "$DIR/bin 下没有 dangerous-server-*（没构建，或快照不自包含）"
fi

# ── 4. MANIFEST 自称的版本 ─────────────────────────────────────
if [[ -f "$DIR/MANIFEST.json" ]]; then
  MV="$(sed -n 's/.*"version"[[:space:]]*:[[:space:]]*"\([^"]*\)".*/\1/p' "$DIR/MANIFEST.json" | head -1)"
  if [[ -n "$MV" && "$MV" != "$VERSION" ]]; then
    bad "MANIFEST.json 的 version=$MV 与 VERSION 文件 $VERSION 不一致"
  fi
fi

echo
if [[ "$FAIL" -ne 0 ]]; then
  echo "结论：✗ 版本不一致，别切软链（先按上面的提示重建）" >&2
  exit 1
fi
echo "结论：✓ 三处版本一致（${VERSION}）"
