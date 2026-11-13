#!/usr/bin/env bash
# 三处版本号互校：VERSION 文件 / 前端构建常量 / 后端二进制的 vcs 信息。
#
# 用法: ./deploy/check-version.sh [快照目录]
#   缺省先取 /opt/dangerous/current（服务器上的用法），再退回 releases/CURRENT。
#   🔴 走缺省值时会**在第一行打印实际目录的绝对路径 + 它来自哪里**（v0.45.0）：
#     「命令行显式给了 /x/y」和「走默认落到同一个 /x/y」在命令行上长得不一样，
#     但输出里必须也是一眼可分的 —— 否则「我验了」和「我验了另一份」同形。
#     验收命令的对象必须显式给出；默认值让这句话变假，所以默认必须被写成明话。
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
DIR_SRC="命令行指定"
if [[ -z "$DIR" ]]; then
  if [[ -d /opt/dangerous/current ]]; then
    DIR="/opt/dangerous/current"
    DIR_SRC="默认：/opt/dangerous/current"
  elif [[ -f "$ROOT/releases/CURRENT" ]]; then
    # releases/CURRENT 里存的是相对仓库根的路径。
    REL="$(cat "$ROOT/releases/CURRENT")"
    DIR_SRC="默认：releases/CURRENT"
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

# 🔴 变量一律写成 ${VAR}：紧跟中文全角括号时 bash 会把多字节字符吞进变量名，
#    `$DIR（` 会被当成变量 `DIR（` → unbound variable（实测踩到，本脚本第一行就炸）。
echo "检查目录：${DIR}（${DIR_SRC}）"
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
# bin_verified：MANIFEST 自称「这份快照的二进制在发布时是否核验过」。
# 三值语义，缺一不可（见下面用它的地方）：
#   true  = 发布时有 go 且核过（vcs.revision 等于当时的 HEAD）
#   false = 发布时没有 go，是带 --allow-unverified-bin 放行的
#   缺字段 = v0.45.0 之前的快照，那时还没有这个字段
# 🔴 验收侧**绝对不许回写**这个字段。发布物的自述之所以可信，是因为它不可能被
#    事后改写；一旦 check-version.sh 把 false 改成 true，MANIFEST 就退化成
#    「谁跑过谁签名」的记账本，而它还被 SHA256SUMS 覆盖 —— 那种文件在排查
#    「线上和 tag 对不上」时一个字都不能采信。本机补验的**结论**属于报告，
#    不属于发布物，两者必须存在两个地方。
MANIFEST_BIN_VERIFIED=""
if [[ -f "$DIR/MANIFEST.json" ]]; then
  MANIFEST_COMMIT="$(sed -n 's/.*"commit"[[:space:]]*:[[:space:]]*"\([^"]*\)".*/\1/p' \
    "$DIR/MANIFEST.json" | head -1)"
  # 用 sed -E：BSD sed 不支持 BRE 的 `\|` 交替（GNU 才支持），
  # 而本脚本要在 macOS 上跑。写成 BRE 会让这条静默匹配不到 —— 「缺席读成通过」。
  MANIFEST_BIN_VERIFIED="$(sed -nE 's/.*"bin_verified"[[:space:]]*:[[:space:]]*(true|false).*/\1/p' \
    "$DIR/MANIFEST.json" | head -1 || true)"
fi
if [[ -n "$MANIFEST_COMMIT" ]]; then
  inf "MANIFEST 声明的提交：$MANIFEST_COMMIT"
fi

# 本机有没有 go：只问一次（以前在循环里逐次 `command -v go`）。
HAVE_GO=0
if command -v go >/dev/null 2>&1; then HAVE_GO=1; fi

# bin_verified 的读取者（这是它唯一的消费者，别的地方不要再读）
case "$MANIFEST_BIN_VERIFIED" in
  true)
    ok "MANIFEST 声明：本快照的二进制已随构建核验（bin_verified=true）" ;;
  "")
    inf "MANIFEST 无 bin_verified 字段（v0.45.0 之前的快照），跳过这条元信息；仍按 buildinfo 核验" ;;
  false)
    if [[ "$HAVE_GO" == "1" ]]; then
      # 字段被「解决」而不是被「记录」：false 不是判决，是一个待办，
      # 本机有 go 就当场把待办消掉（结论写在下面那些 ok/bad 里）。
      inf "MANIFEST 自述 bin_verified=false（发布机没有 Go，二进制未经 commit 核验）—— 本机补验，结论见下"
    else
      bad "MANIFEST 自述 bin_verified=false，而本机也没有 Go：这份快照的二进制**从未被核验过**"
      inf "⇒ 换一台有 Go 的机器跑本脚本，否则「线上跑的是不是 tag 里那份代码」这个问题没人回答过。"
    fi ;;
esac

BINS=0       # 遇到几个二进制（诊断用：区分「一个都没有」与「都验过了」）
VERIFIED=0   # **真正验过几个** —— 数结果，不数经过
for bin in "$DIR"/bin/dangerous-server-*; do
  [[ -f "$bin" ]] || continue
  BINS=$((BINS + 1))
  NAME="$(basename "$bin")"
  _this_ok=0

  # 🔴 没有 Go 时必须**明确报红**，绝不能静默通过。
  # 「本机没装 Go 所以跳过」在无人值守的验收里等价于「这一项永远绿灯」，
  # 而它保护的恰恰是最要紧的那件事：线上跑的是不是 tag 里那份代码。
  if [[ "$HAVE_GO" == "0" ]]; then
    bad "本机没有 Go 工具链，无法读取 $NAME 的 vcs 信息"
    inf "请在有 Go 的机器上执行本脚本，或手动运行：go version -m \"$bin\" | grep 'vcs\\.'"
    inf "若这份快照的 bin_verified=false（产自没有 Go 工具链的机器），请换一台有 Go 的机器重新验收；验收不认任何放行开关。"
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
    _this_ok=1
  fi
  # MANIFEST 里的 commit 在 make-release.sh 里是 `git rev-parse --short HEAD`，
  # 短哈希，所以只比前缀。
  if [[ -n "$MANIFEST_COMMIT" ]]; then
    case "$REVISION" in
      "$MANIFEST_COMMIT"*) : ;;
      *)
        bad "$NAME 的提交 $REVISION 与 MANIFEST 声明的 $MANIFEST_COMMIT 不一致"
        _this_ok=0 ;;
    esac
  fi
  # +1 放在**所有 bad 分支之后**：写在开头就会变成「数我开始验了几个」，
  # 和 BINS 一个病，只是换了个名字。
  if [[ "$_this_ok" == "1" ]]; then
    VERIFIED=$((VERIFIED + 1))
  fi
done
if [[ "$BINS" -eq 0 ]]; then
  bad "$DIR/bin 下没有 dangerous-server-*（没构建，或快照不自包含）"
fi
# 🔴 数结果，不数经过。
#   `BINS` 数的是「遇到几个」：8 个二进制全走「没有 go → bad → continue」时
#   `BINS=8`，`BINS > 0` **通过**。今天仍然是红的，靠的是 `bad` 置了 FAIL=1,
#   **不是 BINS 兜住的**。而 `bad` 是函数、可以被改成 `inf`（一种很常见的
#   「降噪」改动），那一刻整条判据就静默变绿。
#   所以另立一个只数成功的计数器，并在循环外断言它 > 0：
#   「一个都没验成」和「全验过了」必须分得开。
if [[ "$BINS" -gt 0 && "$VERIFIED" -eq 0 ]]; then
  bad "没有任何一个二进制通过核验（遇到 ${BINS} 个，验过 0 个）—— 别把「全部跳过」读成「全部通过」"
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
