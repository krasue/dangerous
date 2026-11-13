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
TOTAL=19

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

# ── 夹具 E：引用完整性契约（四条）─────────────────────────────────────
# 守的不是行为，是「闭环有没有断一头」：生产侧开一道门，验收侧必须是墙。
# 这段判据的实现由 engineer-2 提供并复核（`/tmp/switch-contract.sh`
# sha256=71d730da90f69885f41bff5feb8ca400b24dded4778b6aec7923b45b2c1f469a），
# **逻辑一个字没改**，只接到本脚本的失败汇总上。
#
# 为什么不是「开关名各恰好一次」：开关名在 make-release.sh 里合法地出现 6 次
# （usage heredoc、帮助段、case 分支、MANIFEST 证明串、两条告警）。判出现次数
# 会把 5 处文案判红、把唯一入口判绿 —— **判 token 不判属性**，
# 和「`fetch(req)` 还在就放过」是同一个形状。
#
# 扫描集排除 `*.selftest.sh`：自测必须写出开关名才能测它。
# 代价（记录在案的缺口）：有人可以把运行时脚本改名成 `*.selftest.sh` 绕过第②条 ——
# 靠评审（改名的 diff 一眼可见），不靠判据。
_switch_scan() { # <文件> mentions|branches|binver → 次数；读不到打印 missing
  local f="$1" mode="$2" code
  if [[ ! -f "$f" ]]; then printf 'missing\n'; return 0; fi
  code="$(sed -e 's/[[:space:]]#.*$//' -e '/^[[:space:]]*#/d' "$f")"
  case "$mode" in
    branches) printf '%s\n' "$code" | grep -cE '^[[:space:]]*--allow-unverified-bin([|)])' || true ;;
    mentions) printf '%s\n' "$code" | grep -c -e '--allow-unverified-bin' || true ;;
    binver)   printf '%s\n' "$code" | grep -c -e 'bin_verified' || true ;;
    *) printf 'bad-mode\n' ;;
  esac
}

check_switch_contract() { # <仓库根>
  local root="${1:-.}" bad=0 scanany=0 total_branches=0 owner_branches=0
  local f n name other_branches="" foreign_mentions="" w r

  for f in "$root"/deploy/*.sh; do
    name="$(basename "$f")"
    case "$name" in *.selftest.sh) continue ;; esac
    scanany=1
    n="$(_switch_scan "$f" branches)"
    if [[ "$n" == "missing" ]]; then
      printf '✗ 读不到 %s（路径不对？不写跳过分支）\n' "$f" >&2
      bad=1
      continue
    fi
    total_branches=$((total_branches + n))
    if [[ "$name" == "make-release.sh" ]]; then
      owner_branches=$n
    elif [[ "$n" -gt 0 ]]; then
      other_branches="$other_branches ${name}=${n}"
    fi
    n="$(_switch_scan "$f" mentions)"
    if [[ "$n" == "missing" ]]; then
      bad=1
    elif [[ "$n" -gt 0 && "$name" != "make-release.sh" ]]; then
      foreign_mentions="$foreign_mentions ${name}=${n}"
    fi
  done
  if [[ "$scanany" -eq 0 ]]; then
    printf '✗ %s/deploy 下没有任何运行时 .sh（扫了个空不等于通过）\n' "$root" >&2
    return 1
  fi

  # ① 解析分支：合计恰好 1 处，且必须在 make-release.sh
  if [[ "$total_branches" -eq 0 ]]; then
    printf '✗ --allow-unverified-bin 一处解析分支都没有（开关变成纯文案：加了不生效，也没人会发现）\n' >&2
    bad=1
  elif [[ -n "$other_branches" ]]; then
    printf '✗ 解析分支不许散到 make-release.sh 之外，却在%s 里出现\n' "$other_branches" >&2
    bad=1
  elif [[ "$owner_branches" -ne 1 ]]; then
    printf '✗ 在 make-release.sh 里的解析分支必须恰好 1 处，实际 %s 处\n' "$owner_branches" >&2
    bad=1
  else
    printf '✓ 解析分支唯一，且在 make-release.sh\n'
  fi

  # ② 开关名只许出现在 make-release.sh（验收侧要用 bin_verified 指认，不用开关名）
  if [[ -n "$foreign_mentions" ]]; then
    printf '✗ 开关名只许出现在 make-release.sh，却在%s 里出现（验收侧要用 bin_verified 指认，不用开关名）\n' \
      "$foreign_mentions" >&2
    bad=1
  else
    printf '✓ 开关名只在 make-release.sh（验收侧没有关掉自己的按钮）\n'
  fi

  # ③ bin_verified：写入侧与读取侧各至少一次。它锚的是「这份快照核过没核过」这个事实；
  #    只有一侧时，改字段名不会有任何东西变红。
  w="$(_switch_scan "$root/deploy/make-release.sh" binver)"
  r="$(_switch_scan "$root/deploy/check-version.sh" binver)"
  if [[ "$w" == "missing" || "$r" == "missing" ]]; then
    printf '✗ bin_verified 契约读不到文件（make-release=%s check-version=%s）\n' "$w" "$r" >&2
    bad=1
  elif [[ "$w" -lt 1 || "$r" -lt 1 ]]; then
    printf '✗ bin_verified 必须写入侧与读取侧都出现（make-release=%s check-version=%s）——\n' "$w" "$r" >&2
    printf '  只有一侧时，改字段名不会有任何东西变红\n' >&2
    bad=1
  else
    printf '✓ bin_verified 两侧都在（写 %s 处 / 读 %s 处）\n' "$w" "$r"
  fi

  return "$bad"
}

IDX=$((IDX + 1)); _line "引用完整性契约：解析分支唯一 / 开关名只许生产侧 / bin_verified 双侧"
ASSERTS=$((ASSERTS + 1))
if check_switch_contract "$ROOT" > "$TMP/contract.out" 2>&1; then
  sed 's/^/  /' "$TMP/contract.out"
else
  sed 's/^/  /' "$TMP/contract.out" >&2
  _fail "引用完整性契约不成立（见上），契约四条写在 check_switch_contract 的注释里"
fi

# ── 夹具 F：不可移植的 grep 写法 ─────────────────────────────────────
# 由来：`grep -c 'a\|b'`（BRE 交替）在某些环境**返回 0 个匹配且不报错**，
# 而在 Pi 的 GNU grep 上是对的。这类缺陷最危险的地方是「在开发机永远绿」——
# 一个在 A 机器静默误判、在 B 机器正确的判据，比一个稳定的 bug 难发现得多。
# 我就是被它骗到「make-release.sh 里没有位置参数」这个错结论（`\$1` 匹配不到 `${1:-}`），
# 差点写出一条会打死每次发布的判据。
#
# 判据本身必须自证有效：先在**人为种了坏写法**的副本上跑，必须能找出来。
_count_nonportable() { # <文件> → 非注释行里出现「反斜杠+竖线」的行数
  grep -nF '\|' "$1" 2>/dev/null | grep -vcE '^[0-9]+:[[:space:]]*#' || true
}

IDX=$((IDX + 1)); _line "可移植性：deploy/*.sh 里不许出现 BRE 交替（\\|）"
printf "grep -c 'a\\\\|b' x\n" > "$TMP/planted.sh"
ASSERTS=$((ASSERTS + 1))
if [[ "$(_count_nonportable "$TMP/planted.sh")" -ge 1 ]]; then
  echo "  ✓ 正控：种进去的坏写法能被找出来（判据本身有效）"
else
  _fail "正控失败：种了 '\\|' 却一个都没找到 —— 判据自己坏了，下面的绿不作数"
fi
ASSERTS=$((ASSERTS + 1))
_np_total=0
for f in "$ROOT"/deploy/*.sh; do
  # 自测脚本本身就是靠「写出这个坏写法」来查它的（scanf 那两行、以及这条注释），
  # 把它算进来必然自红 —— 与第 18 组排除 `*.selftest.sh` 是同一个理由。
  case "$(basename "$f")" in *.selftest.sh) continue ;; esac
  _np_n="$(_count_nonportable "$f")"
  [[ "$_np_n" -gt 0 ]] && _np_total=$((_np_total + _np_n))
done
if [[ "$_np_total" -eq 0 ]]; then
  echo "  ✓ deploy/*.sh 里 0 处（一律 -E / -F）"
else
  _fail "deploy/*.sh 里有 ${_np_total} 处 BRE 交替：改用 grep -E / sed -E"
fi

# ── 扫了个空的守卫 ────────────────────────────────────────────────
# 夹具目录建错、断言被条件包住没跑、脚本提前 return —— 这些都会让自测
# 「跑完了、没报错」，和全过一模一样。所以最后断言**真的执行过足够多**。
echo
if [[ "$ASSERTS" -lt 24 ]]; then
  echo "🔴 只执行了 ${ASSERTS} 条断言（应 ≥ 24）：有夹具没跑到，本次结论无效" >&2
  exit 1
fi
if [[ "$FAILS" -ne 0 ]]; then
  echo "结论：✗ ${FAILS} 项失败（共 ${ASSERTS} 条断言）" >&2
  exit 1
fi
echo "结论：✓ ${ASSERTS} 条断言全部通过（门禁自身有话可说了）"
