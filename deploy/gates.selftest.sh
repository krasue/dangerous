#!/usr/bin/env bash
# deploy/ 三条门禁的自测（v0.45.0）。
#
# 用法: ./deploy/gates.selftest.sh
#
# ── 为什么需要它 ────────────────────────────────────────────────────
# 发布路径上「唯一不说谎的东西」就是这三个脚本，而它们此前**没有任何测试**：
#   · deploy/check-frontend-version.sh    前端产物与源是否一致（退出码 6）
#   · deploy/make-release.sh              打 tag 前的指针 / 二进制校验
#   · deploy/check-version.sh             快照期三处版本互校
# 今天这三笔改动是靠手工夹具 + 一次性 clone 验的 —— 那是对的，但那是一次性的。
# 下一个改它们的人（可能还是我）只能重新想一遍「该验什么」。
#
# ── 三条硬约束，违反任一条这份自测就会变成新的假绿 ──────────────────
# ① **不依赖 go、不依赖 PostgreSQL、不依赖网络**。需要 buildinfo 的地方用假 go
#    （下面 _fakego）喂受控文本 —— 一旦让它真编，自测立刻变成
#    「本机没有 go，跳过」，那正是这一天在杀的东西。
# ② **每条夹具断言「为什么红」，不只是「红了」**。门禁坏成「无论输入都 exit 1」
#    时，只判「非 0」的夹具会全绿。所以每条查三样：退出码是**那一个**、
#    stderr 里有能指名原因的短语、**其他原因的短语不出现**。
# ③ **必须有正向控制**。只有负面夹具的自测只证明了「这些脚本会红」，
#    而那是所有坏门禁的共同特征。
#
# ── 夹具必须对应真实事故，不是「覆盖一个分支」 ───────────────────────
# 每条的由来写在它上方。判据：删掉它，哪一个**具体事故**会重新变得不可检测？
# 若答案是「另一条夹具也覆盖」，那就是重复，也该删。
#
# ── 环境坑（实测）─────────────────────────────────────────────────
# 一律用 `grep -E` / `grep -F`，**不要用 BRE 的 `\|` 交替**：某些环境的 grep
# （含 WorkBuddy 自带的 shim）对 `\|` 返回 0 个匹配且不报错，于是「没匹配到」
# 和「不存在」同形。这个坑今天已经骗过我一次（把「grep 无输出」读成「脚本里
# 没有 $1」，差点据此改坏发布命令）。
set -uo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
TMP="$(mktemp -d)"
cleanup() { rm -rf "$TMP"; }
trap cleanup EXIT

FE="$ROOT/deploy/check-frontend-version.sh"
MR="$ROOT/deploy/make-release.sh"
CV="$ROOT/deploy/check-version.sh"
VER="v9.9.9"

ASSERTS=0
FAILS=0
IDX=0
TOTAL=18

_fail() { echo "  ✗ $*" >&2; FAILS=$((FAILS + 1)); }
_line() { echo; echo "[$IDX/$TOTAL] $1"; }

# 期望：退出码 == $2；输出含短语 $3；若给了 $4，则输出**不得**含它。
_expect() { # <期望码> <必含短语> <禁止短语|空>
  ASSERTS=$((ASSERTS + 1))
  local ok=0
  [[ "$RC" == "$1" ]] || { _fail "退出码期望 $1，实得 $RC"; ok=1; }
  printf '%s' "$OUT" | grep -qF -- "$2" || { _fail "输出里没有「$2」"; ok=1; }
  if [[ -n "${3:-}" ]] && printf '%s' "$OUT" | grep -qF -- "$3"; then
    _fail "输出里出现了不该出现的「$3」（红的理由变了）"; ok=1
  fi
  if [[ "$ok" == "0" ]]; then echo "  ✓ exit $RC"; fi
  return 0
}

_run() { OUT="$("$@" 2>&1)"; RC=$?; }

# ── 假 go：只回 buildinfo，不编译、不需要工具链 ─────────────────────
# 与 make-release.sh 里 _stamp 的调用形状对齐：go version -m <bin>
mkdir -p "$TMP/bin"
cat > "$TMP/bin/go" <<'FAKEGO'
#!/bin/sh
if [ "$1" = "version" ] && [ "$2" = "-m" ]; then
  printf '%s: go1.27.3\n\tpath\tfixture\n\tbuild\tvcs.revision=%s\n\tbuild\tvcs.modified=%s\n' \
    "$3" "${FAKE_REV:-0000000000000000000000000000000000000000}" "${FAKE_MOD:-false}"
  exit 0
fi
exit 3
FAKEGO
chmod +x "$TMP/bin/go"
# 有 go 的 PATH / 没有 go 的 PATH。后者刻意只留系统目录（go 装在 ~/.local 里）。
PATH_GO="$TMP/bin:/usr/bin:/bin:/usr/sbin:/sbin"
PATH_NOGO="/usr/bin:/bin:/usr/sbin:/sbin"

# ── 夹具 A：前端产物门（check-frontend-version.sh）──────────────────
# 目录形状：<web>/dist/index.html + <web>/public/**；两者内容一致为基线。
_mkfe() { # <目录>
  local d="$1"
  mkdir -p "$d/web/public" "$d/web/dist/assets"
  printf '<meta name="dangerous-version" content="%s" />\n' "$VER" > "$d/web/dist/index.html"
  printf 'x' > "$d/web/dist/assets/app.js"
  printf 'sw' > "$d/web/public/sw.js"
  printf 'mf' > "$d/web/public/manifest.json"
  cp "$d/web/public/sw.js" "$d/web/dist/sw.js"
  cp "$d/web/public/manifest.json" "$d/web/dist/manifest.json"
}
FE_ROOT="$TMP/fe"
_mkfe "$FE_ROOT"
_run "$FE" "$FE_ROOT/web/dist/index.html" "$VER"

IDX=$((IDX + 1)); _line "前端门：基线（源与产物一致，正向控制）"
_expect 0 "$VER"

# 由来：public/ 缺失曾被读成「无需比对」，而「有人忘了重建」正是最该红的时刻。
IDX=$((IDX + 1)); _line "前端门：public/ 不存在（源不在，必须红）"
mv "$FE_ROOT/web/public" "$FE_ROOT/web/public.bak"
_run "$FE" "$FE_ROOT/web/dist/index.html" "$VER"
_expect 6 "源目录不存在" "内容不同"
mv "$FE_ROOT/web/public.bak" "$FE_ROOT/web/public"

# 由来：比对链是换行分隔的路径流，含空白的文件名会让清单静默错位。
IDX=$((IDX + 1)); _line "前端门：public/ 里有含空白的文件名"
printf 'a' > "$FE_ROOT/web/public/a b.png"; cp "$FE_ROOT/web/public/a b.png" "$FE_ROOT/web/dist/a b.png"
_run "$FE" "$FE_ROOT/web/dist/index.html" "$VER"
_expect 6 "文件名含 ASCII 以外或空白字符" "内容不同"
rm -f "$FE_ROOT/web/public/a b.png" "$FE_ROOT/web/dist/a b.png"

# 由来：实测出来的假绿 —— index.html 放到 <web根>/other/ 下时，WEB_ROOT 仍推导成
# <web根>，旧写法会拿**另一棵树**的 dist 去比并 exit 0。
IDX=$((IDX + 1)); _line "前端门：index.html 不在名为 dist 的目录下"
mkdir -p "$FE_ROOT/web/other"; cp "$FE_ROOT/web/dist/index.html" "$FE_ROOT/web/other/index.html"
_run "$FE" "$FE_ROOT/web/other/index.html" "$VER"
_expect 2 "不在名为 dist 的目录下" "内容不同"
rm -rf "$FE_ROOT/web/other"

# 由来：`（v0.14.0）`→`（v0.44.0）` 都是 6 字节。这条守的**不是一个 bug，是一个
# 已经做对的决定**：禁字节数代理。删掉它，下一轮有人「优化」成 wc -c 就会绿。
IDX=$((IDX + 1)); _line "前端门：字节数相同但内容不同（禁字节数代理）"
printf 'SW' > "$FE_ROOT/web/public/sw.js"        # 与 'sw' 等长，内容不同
cmp -s "$FE_ROOT/web/public/sw.js" "$FE_ROOT/web/dist/sw.js" \
  && _fail "夹具没生效：两份文件仍然逐字节相同"
_run "$FE" "$FE_ROOT/web/dist/index.html" "$VER"
_expect 6 "内容不同：sw.js" "dist 里缺"
printf 'sw' > "$FE_ROOT/web/public/sw.js"

# 由来：从 public 删了文件而 dist 没重建 —— 多出来的产物文件没有源对手，
# 只做逐字节比对时那个循环根本不会经过它。
IDX=$((IDX + 1)); _line "前端门：dist 缺一个源文件"
rm -f "$FE_ROOT/web/dist/manifest.json"
_run "$FE" "$FE_ROOT/web/dist/index.html" "$VER"
_expect 6 "dist 里缺：manifest.json" "dist 里多"
cp "$FE_ROOT/web/public/manifest.json" "$FE_ROOT/web/dist/manifest.json"

# 由来：miss 的逆向形态 —— 产物里多出来的东西没人清点。
IDX=$((IDX + 1)); _line "前端门：dist 多出一个无源的产物文件"
printf 'z' > "$FE_ROOT/web/dist/extra.txt"
_run "$FE" "$FE_ROOT/web/dist/index.html" "$VER"
_expect 6 "dist 里多：extra.txt" "dist 里缺"
rm -f "$FE_ROOT/web/dist/extra.txt"

# 由来：未入库的源文件不会进 git archive，快照里就没有它 —— 本地能跑、目标机不能。
IDX=$((IDX + 1)); _line "前端门：public/ 里有未入库文件"
FE_GIT="$TMP/fe-git"
_mkfe "$FE_GIT"
git -C "$FE_GIT" init -q
git -C "$FE_GIT" add -A
git -C "$FE_GIT" -c user.email=s@t -c user.name=t commit -qm fixture
_run "$FE" "$FE_GIT/web/dist/index.html" "$VER"
_expect 0 "$VER"
printf 'new' > "$FE_GIT/web/public/icon-new.png"; cp "$FE_GIT/web/public/icon-new.png" "$FE_GIT/web/dist/icon-new.png"
_run "$FE" "$FE_GIT/web/dist/index.html" "$VER"
_expect 6 "未入库文件" "内容不同"

# ── 夹具 B：make-release.sh 的指针完整性 ───────────────────────────
# 用一个合成仓库：5 个文件、git archive 秒级、不碰真实仓库。
# 顺序上与 make-release 一致（版本校验 → 工作区干净 → 指针 → tag），
# 所以指针这三条都在任何写操作之前退出。
_mkrel() { # <目录>
  local d="$1"
  mkdir -p "$d/deploy" "$d/web/public" "$d/web/dist/assets" "$d/releases"
  cp "$MR" "$d/deploy/make-release.sh"
  # 🔴 前端门是 make-release 内部调的，缺了它会被判成 exit 127 —— 合成的仓库必须
  #    自带这三条门禁里被调用的那一条，否则测的是「文件不在」而不是判据。
  cp "$FE" "$d/deploy/check-frontend-version.sh"
  # 假 build-backend：只落两个文件，绝不编译（自测不许依赖 go）。
  cat > "$d/deploy/build-backend.sh" <<STUB
#!/bin/sh
mkdir -p "build/\$1"
for a in arm64 amd64; do printf 'fixture-binary-%s-%s' "$VER" "\$a" > "build/\$1/dangerous-server-\$a"; done
STUB
  chmod +x "$d/deploy/build-backend.sh"
  mkdir -p "$d/build/$VER"
  # 夹具二进制里**必须带版本串**：make-release 用它做「-X 注入生效」的旁证，
  # 不带就会被判成「注入没生效 → 重建」。这是夹具自身的坑，第一次跑就踩到了。
  for a in arm64 amd64; do printf 'fixture-binary-%s-%s' "$VER" "$a" > "$d/build/$VER/dangerous-server-$a"; done
  echo "$VER" > "$d/VERSION"
  printf '# CHANGELOG\n\n## %s\n\n夹具用，不发布。\n' "$VER" > "$d/CHANGELOG.md"
  mkdir -p "$d/web/public" "$d/web/dist/assets"
  printf '<meta name="dangerous-version" content="%s" />\n' "$VER" > "$d/web/dist/index.html"
  printf 'x' > "$d/web/dist/assets/app.js"
  printf 'sw' > "$d/web/public/sw.js"; cp "$d/web/public/sw.js" "$d/web/dist/sw.js"
  # dist / build / releases 不入库：make-release 要求工作区干净。
  printf 'web/dist/\nbuild/\nreleases/\n' > "$d/.gitignore"
  git -C "$d" init -q
  git -C "$d" add -A
  git -C "$d" -c user.email=s@t -c user.name=t commit -qm fixture
}

# 由来：CURRENT 悬空 → 末尾 cp 会把它抄进 PREVIOUS，回滚点静默消失。
# v0.44.0 撤回过一版快照，就是当时那条路。
IDX=$((IDX + 1)); _line "make-release：releases/CURRENT 是空文件"
R1="$TMP/r1"; _mkrel "$R1"; : > "$R1/releases/CURRENT"
_run env PATH="$PATH_NOGO" bash "$R1/deploy/make-release.sh" "$VER"
_expect 1 "CURRENT 是空文件" "前置"

IDX=$((IDX + 1)); _line "make-release：releases/CURRENT 指向不存在的目录"
R2="$TMP/r2"; _mkrel "$R2"; echo "releases/v0.0.0_19700101_000000" > "$R2/releases/CURRENT"
_run env PATH="$PATH_NOGO" bash "$R2/deploy/make-release.sh" "$VER"
_expect 1 "CURRENT 指向不存在的目录" "releases/PREVIOUS 指向不存在的目录"
[[ "$(cd "$R2" && git tag -l | grep -cF "$VER" || true)" == "0" ]] \
  || _fail "指针不完整却已经打了 tag"
ASSERTS=$((ASSERTS + 1))

IDX=$((IDX + 1)); _line "make-release：releases/PREVIOUS 指向不存在的目录"
R3="$TMP/r3"; _mkrel "$R3"
echo "releases/v9.9.9_20260101_000000" > "$R3/releases/CURRENT"
mkdir -p "$R3/releases/v9.9.9_20260101_000000"
echo "releases/v0.0.0_19700101_000000" > "$R3/releases/PREVIOUS"
_run env PATH="$PATH_NOGO" bash "$R3/deploy/make-release.sh" "$VER"
_expect 1 "PREVIOUS 指向不存在的目录" "CURRENT 是空文件"

# ── 夹具 C：make-release.sh 的二进制判据（假 go 喂受控 buildinfo）──
# 由来：v0.44.0 的 17:53 预构建 —— 二进制里的 vcs.revision 是构建时的 HEAD
# （52484a5），tag 打在 565a639，MANIFEST 写 565a639，check-version 当场红。
IDX=$((IDX + 1)); _line "make-release：预构建二进制的 commit ≠ HEAD"
R4="$TMP/r4"; _mkrel "$R4"; HEADREV="$(git -C "$R4" rev-parse HEAD)"
_run env PATH="$PATH_GO" FAKE_REV=0000000000000000000000000000000000000000 FAKE_MOD=false \
  bash "$R4/deploy/make-release.sh" "$VER"
_expect 1 "不等于 HEAD" "脏工作区"
[[ "$(git -C "$R4" tag -l | grep -cF "$VER" || true)" == "0" ]] || _fail "二进制不合格却已经打了 tag"
ASSERTS=$((ASSERTS + 1))

# 由来：**注释比实现宽** —— 注释写「modified=true 或 revision 变了」，实现只比后者。
# 复现是六条命令：改文件不提交 → go build → 复原 → revision 相等、二进制是脏的。
IDX=$((IDX + 1)); _line "make-release：revision 相等但 vcs.modified=true"
R5="$TMP/r5"; _mkrel "$R5"; HEADREV5="$(git -C "$R5" rev-parse HEAD)"
_run env PATH="$PATH_GO" FAKE_REV="$HEADREV5" FAKE_MOD=true \
  bash "$R5/deploy/make-release.sh" "$VER"
_expect 1 "脏工作区构建的（vcs.modified=true）" "找不到版本串"
[[ "$(git -C "$R5" tag -l | grep -cF "$VER" || true)" == "0" ]] || _fail "脏二进制却已经打了 tag"
ASSERTS=$((ASSERTS + 1))

# 正向控制：没有它，上面两条只证明「这个脚本会红」。
IDX=$((IDX + 1)); _line "make-release：干净二进制（正向控制，应放行）"
R6="$TMP/r6"; _mkrel "$R6"; HEADREV6="$(git -C "$R6" rev-parse HEAD)"
_run env PATH="$PATH_GO" FAKE_REV="$HEADREV6" FAKE_MOD=false \
  bash "$R6/deploy/make-release.sh" "$VER"
_expect 0 "✓ tag    $VER" "🔴"
MANIFEST6="$(ls -1d "$R6"/releases/${VER}_* 2>/dev/null | head -1)/MANIFEST.json"
ASSERTS=$((ASSERTS + 1))
if grep -qF '"bin_verified": true' "$MANIFEST6" 2>/dev/null; then
  echo "  ✓ MANIFEST 记 bin_verified=true"
else
  _fail "MANIFEST 里没有 \"bin_verified\": true（核过了也必须写，否则「字段不在」会有两种解释）"
fi

# 由来：无 go 时旧写法只打 ⚠ 就放行，把红推迟到 tag/快照之后（v0.44.0 整版重发）。
IDX=$((IDX + 1)); _line "make-release：没有 go 且没给开关（默认硬红）"
R7="$TMP/r7"; _mkrel "$R7"
_run env PATH="$PATH_NOGO" bash "$R7/deploy/make-release.sh" "$VER"
_expect 1 "没有 Go 工具链" "✓ tag"
[[ "$(git -C "$R7" tag -l | grep -cF "$VER" || true)" == "0" ]] || _fail "没有核验就打了 tag"
ASSERTS=$((ASSERTS + 1))
ASSERTS=$((ASSERTS + 1))
if printf '%s' "$OUT" | grep -qF -- "--allow-unverified-bin"; then
  echo "  ✓ 报错里给了逃生门的路子（否则看到红的人不知道该怎么出去）"
else
  _fail "硬红文案没提 --allow-unverified-bin"
fi

# ── 夹具 D：check-version.sh 的「数结果，不数经过」 ─────────────────
_mkcv() { # <目录>
  local d="$1"
  mkdir -p "$d/web/dist/assets" "$d/bin"
  echo "$VER" > "$d/VERSION"
  printf '"%s"' "$VER" > "$d/web/dist/assets/app.js"
  printf 'fixture-binary-arm64' > "$d/bin/dangerous-server-arm64"
  printf '{\n  "version": "%s",\n  "commit": "0000000",\n  "bin_verified": true\n}\n' "$VER" > "$d/MANIFEST.json"
}

# 由来：BINS 数「遇到几个」，8 个全跳过时它等于 8、BINS>0 通过；
# 今天仍然红靠的是 bad 置的 FAIL=1（而 bad 可以被改成 inf）。
IDX=$((IDX + 1)); _line "check-version：没有 go（不许把「全部跳过」读成「全部通过」）"
CV1="$TMP/cv1"; _mkcv "$CV1"
_run env PATH="$PATH_NOGO" bash "$CV" "$CV1"
_expect 1 "没有任何一个二进制通过核验" "三处版本一致"

IDX=$((IDX + 1)); _line "check-version：有 go（正向控制，应 exit 0）"
CV2="$TMP/cv2"; _mkcv "$CV2"
_run env PATH="$PATH_GO" FAKE_REV=0000000 FAKE_MOD=false bash "$CV" "$CV2"
_expect 0 "三处版本一致" "没有任何一个二进制通过核验"

# ── 夹具 E：两个脚本之间的引用完整性 ───────────────────────────────
# 这条守的不是行为，是「闭环有没有断一头」：生产侧开一道门，验收侧必须指认它。
# 与「码表是同一份契约」「check-live 复用同一份 meta 判据」同源。
# 注意接缝是**语义短语**，不是出现次数：开关名在 make-release 里合法地出现多次
# （usage / case 分支 / 报错建议），要求「恰好一次」会把正确实现判红。
IDX=$((IDX + 1)); _line "引用完整性：开关只在两个脚本里，且验收侧指认它"
_leak=""
for f in "$ROOT"/deploy/*.sh; do
  case "$(basename "$f")" in
    make-release.sh|check-version.sh) continue ;;
    # 自测本身当然会提到这个开关（它就在查这件事）。
    gates.selftest.sh) continue ;;
  esac
  if grep -vE '^[[:space:]]*#' "$f" | grep -qF -- "--allow-unverified-bin"; then
    _leak="$_leak $(basename "$f")"
  fi
done
ASSERTS=$((ASSERTS + 1))
if [[ -n "$_leak" ]]; then
  _fail "开关名出现在不该出现的脚本里：$_leak"
else
  echo "  ✓ 其他 deploy/*.sh 里没有这个开关"
fi
ASSERTS=$((ASSERTS + 1))
if grep -qF "不放行验收" "$CV"; then
  echo "  ✓ check-version.sh 明确写了「这个开关不放行验收」"
else
  _fail "check-version.sh 没有指认这个开关（闭环断了一头）"
fi
ASSERTS=$((ASSERTS + 1))
if grep -vE '^[[:space:]]*#' "$MR" | grep -qF -- "--allow-unverified-bin)"; then
  echo "  ✓ make-release.sh 里有 case 分支形态"
else
  _fail "make-release.sh 里没有 --allow-unverified-bin) 分支（开关名只在文案里出现 = 没用）"
fi

# ── 扫了个空的守卫 ────────────────────────────────────────────────
# 夹具目录建错、断言被条件包住没跑、脚本提前 return —— 这些都会让自测
# 「跑完了、没报错」，和全过一模一样。所以最后断言**真的执行过足够多**。
echo
if [[ "$ASSERTS" -lt 19 ]]; then
  echo "🔴 只执行了 ${ASSERTS} 条断言（应 ≥ 19）：有夹具没跑到，本次结论无效" >&2
  exit 1
fi
if [[ "$FAILS" -ne 0 ]]; then
  echo "结论：✗ ${FAILS} 项失败（共 ${ASSERTS} 条断言）" >&2
  exit 1
fi
echo "结论：✓ ${ASSERTS} 条断言全部通过（门禁自身有话可说了）"
