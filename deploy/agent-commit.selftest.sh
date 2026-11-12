#!/usr/bin/env bash
#
# deploy/agent-commit.selftest.sh —— agent-commit.sh 的验收
#
# 为什么每条用例都新建一个仓库
# ─────────────────────────────────────────────────────────────────────────────
# 因为「只在一种输入形态上验过，就把它说成规则」是这套判定最容易犯的错，而且本脚本
# 已经犯过一次：最初把规则写成「status 第二列非空就拒」，只在「改已有文件」上验过。
# 结果新建文件 `git add -N` 之后是 `␣A`（第二列非空、但 index 里只有 0 字节占位），
# 照那个规则，**脚本第一次提交自己就会被自己拒掉**。
#
# 所以这里每条用例都从 `git init` 开始，一种 XY 形态一个仓库，不复用现场。
#
# 覆盖的 XY 形态（这是判定表的全部行）：
#   MM / AM         → 拒（已暂存版本会被顶掉）
#   A␣              → 放行 + **提示**（git add 过的新文件会被别人顺手带走；实测见 agent-commit.sh 判定表）
#   ␣A / M␣         → 放行，且不应出现任何「拒绝」字样
#   ?  → -N → ␣A    → 放行（自举：脚本自己第一次提交就是这种）
#   ␣D / D␣         → 放行（删除）
#
# 另外覆盖：别人的 staged 改动（告知不拦截）、无改动、--check、空信息、非仓库、
# 合并中间态、含空格的路径、`-h` 里「退出码 3 = 已提交成功，禁止重试」的措辞契约。
#
# 用法：bash deploy/agent-commit.selftest.sh
# 无副作用：全部在 mktemp 出来的临时仓库里跑，不碰当前仓库、不联网、不需要账号。

set -uo pipefail

SELF_DIR=$(cd "$(dirname "$0")" && pwd)
TARGET="$SELF_DIR/agent-commit.sh"

if [ ! -f "$TARGET" ]; then
  printf '找不到 %s\n' "$TARGET" >&2
  exit 1
fi

PASS=0
FAIL=0
FAILED_NAMES=()

# ── 断言工具 ────────────────────────────────────────────────────────────────
ok() { PASS=$((PASS + 1)); printf '  ✓ %s\n' "$1"; }
ng() {
  FAIL=$((FAIL + 1))
  FAILED_NAMES+=("$1")
  printf '  ✗ FAIL %s\n' "$1"
  if [ -n "${2:-}" ]; then printf '%s\n' "$2" | sed 's/^/      /'; fi
}

eq() { # eq <名称> <期望> <实际>
  if [ "$2" = "$3" ]; then ok "$1"; else ng "$1" "$(printf '期望: %s\n实际: %s' "$2" "$3")"; fi
}

contains() { # contains <名称> <文本> <子串>
  case "$2" in
    *"$3"*) ok "$1" ;;
    *) ng "$1" "$(printf '期望包含: %s\n实际: %s' "$3" "$(printf '%s' "$2" | head -c 600)")" ;;
  esac
}

not_contains() { # not_contains <名称> <文本> <子串>
  case "$2" in
    *"$3"*) ng "$1" "$(printf '不应包含: %s\n实际: %s' "$3" "$(printf '%s' "$2" | head -c 600)")" ;;
    *) ok "$1" ;;
  esac
}

# ── 现场准备 ────────────────────────────────────────────────────────────────
newrepo() {
  local d
  d=$(mktemp -d "${TMPDIR:-/tmp}/agent-commit-selftest.XXXXXX") || {
    printf 'mktemp 失败\n' >&2; exit 1
  }
  cd "$d" || exit 1
  git init -q .
  git config user.email selftest@local
  git config user.name selftest
  git config commit.gpgsign false
  printf 'A1\n' > a.txt
  printf 'B1\n' > b.txt
  git add .
  git commit -qm init
}

head_count() { git rev-list --count HEAD; }

# 静默运行脚本，把 stdout+stderr 收到全局变量 out / rc
run_commit() {
  out=$("$TARGET" "$@" 2>&1)
  rc=$?
}

printf 'agent-commit.sh 验收（每条用例一个独立临时仓库）\n'
printf '  被测：%s\n' "$TARGET"
printf '  git：%s\n\n' "$(git --version)"

# ═══════════ 拒：MM（已暂存 + 工作区又改） ═══════════════════════════════════
printf 'MM —— 已暂存版本会被顶掉，必须拒\n'
newrepo
printf 'A2\n' > a.txt && git add a.txt && printf 'A3\n' > a.txt
before=$(head_count)
run_commit -m "should refuse" -- a.txt
[ "$rc" -ne 0 ] && ok "MM 目标：拒绝提交（非 0 退出）" || ng "MM 目标：拒绝提交（非 0 退出）" "实际退出码 $rc"
contains "MM 目标：说明是「已暂存版本会被顶掉」" "$out" "已暂存版本会被顶掉"
contains "MM 目标：给出出路 1（用不带 pathspec 的 git commit）" "$out" "git commit -m"
contains "MM 目标：给出出路 2（先 restore --staged 再用脚本）" "$out" "git restore --staged"
eq "MM 目标：没有产生提交" "$before" "$(head_count)"
eq "MM 目标：index 里仍是已暂存版本（A2）" "A2" "$(git show :a.txt)"

# ═══════════ 拒：AM（新文件已暂存 + 工作区又改） ════════════════════════════
printf '\nAM —— 同上，新文件形态\n'
newrepo
printf 'one\n' > n.sh && git add n.sh && printf 'two\n' > n.sh
before=$(head_count)
run_commit -m "should refuse" -- n.sh
[ "$rc" -ne 0 ] && ok "AM 目标：拒绝提交" || ng "AM 目标：拒绝提交" "实际退出码 $rc"
contains "AM 目标：说明原因" "$out" "已暂存版本会被顶掉"
eq "AM 目标：没有产生提交" "$before" "$(head_count)"

# ═══════════ 放行：A␣（已暂存新文件，工作区与 index 一致） ══════════════════
printf '\nA␣ —— 放行，进库应为 index 内容；但要提示「别人会顺手带走它」\n'
newrepo
printf 'staged-content\n' > n.sh && git add n.sh
eq "A␣ 目标：前置条件 status 是「A␣」" "A " "$(git status --porcelain -- n.sh | cut -c1-2)"
run_commit -m "commit A" -- n.sh
[ "$rc" -eq 0 ] && ok "A␣ 目标：提交成功" || ng "A␣ 目标：提交成功" "$out"
eq "A␣ 目标：进库内容 = index 内容" "staged-content" "$(git show HEAD:n.sh)"
not_contains "A␣ 目标：不拦（不出现「拒绝」）" "$out" "拒绝"
# 这一格是「告知不拦截」：git add 过的新文件摆在共享 index 里，别人一次普通 commit 就带走了。
contains "A␣ 目标：提示「别人会顺手带走」" "$out" "顺手带走"
contains "A␣ 目标：提示里给出实测差别（git add 会被扫走 / -N 不会）" "$out" "no changes added to commit"

# ═══════════ 放行：␣A（git add -N，第二列非空但无内容可丢） ════════════════
printf '\n␣A —— 放行（第二列非空 ≠ 有内容可丢），且不应报异常\n'
newrepo
printf 'intent-content\n' > n.sh && git add -N n.sh
eq "␣A 目标：前置条件 status 是「␣A」" " A" "$(git status --porcelain -- n.sh | cut -c1-2)"
run_commit -m "commit intent" -- n.sh
[ "$rc" -eq 0 ] && ok "␣A 目标：提交成功" || ng "␣A 目标：提交成功" "$out"
eq "␣A 目标：进库内容 = 工作区内容" "intent-content" "$(git show HEAD:n.sh)"
not_contains "␣A 目标：不把它当异常（不出现「拒绝」）" "$out" "拒绝"
eq "␣A 目标：提交后工作区干净" "" "$(git status --porcelain -- n.sh)"

# ═══════════ 放行：??（自举 —— 脚本第一次提交自己就是这种） ════════════════
printf '\n?? —— 未跟踪文件，脚本应自己 git add -N 后提交（自举）\n'
newrepo
printf 'brand-new\n' > new.sh
eq "?? 目标：前置条件 status 是「??」" "??" "$(git status --porcelain -- new.sh | cut -c1-2)"
run_commit -m "commit untracked" -- new.sh
[ "$rc" -eq 0 ] && ok "?? 目标：提交成功（自举）" || ng "?? 目标：提交成功（自举）" "$out"
eq "?? 目标：进库内容 = 工作区内容" "brand-new" "$(git show HEAD:new.sh)"
eq "?? 目标：提交后工作区干净" "" "$(git status --porcelain -- new.sh)"

# ═══════════ 别人的 staged：告知，不拦截 ═════════════════════════════════════
printf '\nindex 里有别人的 staged 文件 —— 只告知，不拦截\n'
newrepo
printf 'B2\n' > b.txt && git add b.txt          # 别人的 staged 改动
printf 'A2\n' > a.txt                            # 我的目标
run_commit -m "only a" -- a.txt
[ "$rc" -eq 0 ] && ok "有别人的 staged 时：仍然提交成功（不替人做决定）" || ng "有别人的 staged 时：仍然提交成功" "$out"
eq "有别人的 staged 时：提交只含 a.txt" "a.txt" "$(git diff-tree --no-commit-id --name-only -r HEAD)"
eq "有别人的 staged 时：b.txt 仍留在暂存区" "b.txt" "$(git diff --cached --name-only)"
contains "有别人的 staged 时：提示里点名了 b.txt" "$out" "b.txt"
contains "有别人的 staged 时：说明不会被带走" "$out" "不会被带走"

# ═══════════ 放行：删除 ═════════════════════════════════════════════════════
printf '\n删除（␣D / D␣）—— 放行，且应从树中移除\n'
newrepo
rm -f b.txt                                      # ␣D：工作区删除，未暂存
run_commit -m "delete b" -- b.txt
[ "$rc" -eq 0 ] && ok "␣D 目标：提交成功" || ng "␣D 目标：提交成功" "$out"
eq "␣D 目标：文件已从树中移除" "0" "$(git ls-tree --name-only HEAD | grep -c '^b\.txt$')"

newrepo
git rm -q b.txt                                  # D␣：已暂存删除
run_commit -m "delete b staged" -- b.txt
[ "$rc" -eq 0 ] && ok "D␣ 目标：提交成功" || ng "D␣ 目标：提交成功" "$out"
eq "D␣ 目标：文件已从树中移除" "0" "$(git ls-tree --name-only HEAD | grep -c '^b\.txt$')"

# ═══════════ 拒：无改动 ═════════════════════════════════════════════════════
printf '\n无改动 —— 拒绝，且要说清是「没有改动」而不是转述 git 原文\n'
newrepo
before=$(head_count)
run_commit -m "nothing" -- a.txt
[ "$rc" -ne 0 ] && ok "无改动：拒绝提交" || ng "无改动：拒绝提交" "实际退出码 $rc"
contains "无改动：说明「没有改动」" "$out" "没有改动"
eq "无改动：没有产生提交" "$before" "$(head_count)"

# ═══════════ --check：只检查，不提交 ════════════════════════════════════════
printf '\n--check —— 只检查不提交\n'
newrepo
printf 'A2\n' > a.txt
before=$(head_count)
run_commit --check -- a.txt
[ "$rc" -eq 0 ] && ok "--check：检查通过（退出 0）" || ng "--check：检查通过" "$out"
eq "--check：HEAD 未变" "$before" "$(head_count)"
contains "--check：列出了目标文件" "$out" "a.txt"
contains "--check：说明未提交" "$out" "--check"

printf '\n--check 在 MM 目标上应拒绝\n'
newrepo
printf 'A2\n' > a.txt && git add a.txt && printf 'A3\n' > a.txt
run_commit --check -- a.txt
[ "$rc" -ne 0 ] && ok "--check：MM 目标也拒绝" || ng "--check：MM 目标也拒绝" "实际退出码 $rc"

# ═══════════ 拒：参数与环境问题 ═════════════════════════════════════════════
printf '\n参数与环境校验\n'
newrepo
printf 'A2\n' > a.txt
run_commit -m "   " -- a.txt
[ "$rc" -ne 0 ] && ok "空提交信息：拒绝" || ng "空提交信息：拒绝" "实际退出码 $rc"
contains "空提交信息：说明原因" "$out" "提交信息是空的"

run_commit -m "x" --
[ "$rc" -ne 0 ] && ok "没给路径：拒绝" || ng "没给路径：拒绝" "实际退出码 $rc"

run_commit -- a.txt
[ "$rc" -ne 0 ] && ok "没给提交信息：拒绝" || ng "没给提交信息：拒绝" "实际退出码 $rc"

printf '\n-F 信息文件（多行信息不该被折叠）\n'
newrepo
printf 'A2\n' > a.txt
printf '第一行标题\n\n正文第二段\n' > msg.txt
run_commit -F msg.txt -- a.txt
[ "$rc" -eq 0 ] && ok "-F 信息文件：提交成功" || ng "-F 信息文件：提交成功" "$out"
eq "-F 信息文件：标题正确" "第一行标题" "$(git log -1 --pretty=%s)"
eq "-F 信息文件：正文保留" "正文第二段" "$(git log -1 --pretty=%b | sed -n '/正文/p')"

printf '\n合并中间态（MERGE_HEAD 存在）应拒绝\n'
newrepo
printf 'A2\n' > a.txt
: > "$(git rev-parse --absolute-git-dir)/MERGE_HEAD"
run_commit -m "during merge" -- a.txt
[ "$rc" -ne 0 ] && ok "合并中间态：拒绝" || ng "合并中间态：拒绝" "实际退出码 $rc"
contains "合并中间态：说明原因" "$out" "中间态"

printf '\n不在 git 仓库里应拒绝\n'
norepo=$(mktemp -d "${TMPDIR:-/tmp}/agent-commit-norepo.XXXXXX")
out=$(cd "$norepo" && "$TARGET" -m "x" -- whatever.txt 2>&1)
rc=$?
[ "$rc" -ne 0 ] && ok "非仓库：拒绝" || ng "非仓库：拒绝" "实际退出码 $rc"
contains "非仓库：说明原因" "$out" "不在 git 仓库"

# ═══════════ 路径处理：空格、目录、- 开头 ═══════════════════════════════════
printf '\n路径处理\n'
newrepo
printf 'spaced\n' > "sp ace.txt"
run_commit -m "commit spaced path" -- "sp ace.txt"
[ "$rc" -eq 0 ] && ok "含空格的路径：提交成功" || ng "含空格的路径：提交成功" "$out"
eq "含空格的路径：内容正确" "spaced" "$(git show "HEAD:sp ace.txt")"

newrepo
printf 'dash\n' > -dash.txt
run_commit -m "commit dash path" -- -dash.txt
[ "$rc" -eq 0 ] && ok "以 - 开头的路径（在 -- 之后）：提交成功" || ng "以 - 开头的路径：提交成功" "$out"
eq "以 - 开头的路径：内容正确" "dash" "$(git show "HEAD:-dash.txt")"

newrepo
mkdir -p sub && printf 'x\n' > sub/x.txt && printf 'y\n' > sub/y.txt
run_commit -m "commit dir" -- sub
[ "$rc" -eq 0 ] && ok "目录参数：提交成功" || ng "目录参数：提交成功" "$out"
eq "目录参数：两个文件都进库" "sub/x.txt sub/y.txt" "$(git diff-tree --no-commit-id --name-only -r HEAD | sort | tr '\n' ' ' | sed 's/ $//')"

# ═══════════ 自检的两侧：根提交（--root）与「少提交」（missing） ═════════════
printf '\n自检：根提交下不能空转（git diff-tree 少了 --root 就什么都看不到）\n'
# 一个「还没有任何提交」的仓库 —— 本脚本自举时的真实形态。若自检读不到进库文件，
# 它会打印「0 个文件」并退出 0：看着像成功，其实一个文件都没核对。
rootrepo=$(mktemp -d "${TMPDIR:-/tmp}/agent-commit-root.XXXXXX")
cd "$rootrepo" || exit 1
git init -q .
git config user.email selftest@local
git config user.name selftest
git config commit.gpgsign false
printf 'first\n' > first.txt
run_commit -m "root commit" -- first.txt
[ "$rc" -eq 0 ] && ok "根提交：提交成功" || ng "根提交：提交成功" "$out"
eq "根提交：HEAD 是根提交（没有父）" "1" "$(git rev-list --count HEAD)"
contains "根提交：自检看见了文件（不是「0 个文件」）" "$out" "1 个文件"
not_contains "根提交：不出现「0 个文件」" "$out" "0 个文件"

printf '\n自检：改名形态下新旧两个名字都要算「进库」（否则 missing 会误报）\n'
# 实测结论（别按直觉写）：`--name-only` 在 rename 检测开着时**新旧两个名字都列**，
# `git mv b.txt c.txt` → `b.txt|c.txt|`。所以这一格验的是「自检的集合完整性」，
# 不是「--no-renames 必需」——我一开始正是那么以为的，变异掉 --no-renames 后 75/0 全绿，
# 证明那个理由不存在。理由要写量过的那个。
newrepo
git -c diff.renames=true mv b.txt c.txt
run_commit -m "rename b to c" -- b.txt c.txt
[ "$rc" -eq 0 ] && ok "改名：提交成功，且未被判成 missing" || { ng "改名：提交成功，且未被判成 missing" "$out"; }
not_contains "改名：不出现 exit 4 的「缺这些文件」" "$out" "缺这些文件"
eq "改名：树上只剩新名字" "c.txt" "$(git ls-tree --name-only HEAD | grep -E '^[bc]\.txt$')"

printf '\n自检：点名了却没进库 → exit 4（用 git 垫片模拟，这一侧没有自然触发形状）\n'
# 为什么用垫片：`--only` 少提交一个目标，只在「读 status 之后、commit 之前文件被改了」
# 时才自然发生；单进程里造不出来。垫片只做一件事：把 diff-tree 的第一条路径吞掉，
# 等价于「git 说它没进库」。验的是我的判定逻辑，不是我猜的 git 行为。
newrepo
printf 'A2\n' > a.txt
printf 'B2\n' > b.txt
shim=$(mktemp -d "${TMPDIR:-/tmp}/agent-commit-shim.XXXXXX")
realgit=$(command -v git)
cat > "$shim/git" <<SHIM
#!/usr/bin/env bash
for a in "\$@"; do
  if [ "\$a" = "diff-tree" ]; then
    "$realgit" "\$@" | tr '\\0' '\\n' | tail -n +2 | tr '\\n' '\\0'
    exit 0
  fi
done
exec "$realgit" "\$@"
SHIM
chmod +x "$shim/git"
out=$(PATH="$shim:$PATH" "$TARGET" -m "two targets" -- a.txt b.txt 2>&1)
rc=$?
eq "missing：退出码是 4" "4" "$rc"
contains "missing：第一行先写结果（已提交成功）" "$out" "已提交成功（HEAD 已前进）"
contains "missing：说明少了哪个文件" "$out" "缺这些文件"
contains "missing：提示「禁止重试」" "$out" "勿重试"
contains "missing：说明常见原因是别人同时提交走了" "$out" "被别人提交走"
eq "missing：这一笔确实进了两个文件（证明是自检抓到少报，不是真少提交）" "a.txt b.txt" "$(git diff-tree --no-commit-id --name-only -r --root HEAD | sort | tr '\n' ' ' | sed 's/ $//')"

# ═══════════ 文档契约：退出码 3 的「禁止重试」必须在 -h 里看得见 ═════════════
printf '\n退出码 3 的措辞契约（-h 是这条路唯一的文档）\n'
# 为什么用 -h 而不是 grep 源文件：`-h` 是调用方真会读到的东西。源文件里的注释可以写得很漂亮
# 而 usage() 只截了半截——这条断言就是防那个的（本脚本的 usage() 原先把 `set -uo pipefail`
# 一起打了出来，等于「文档里混进代码」，也在这里被守住）。
out=$("$TARGET" -h 2>&1)
contains "-h：写明退出码 3 是「已提交成功」" "$out" "已提交成功（HEAD 已前进）"
contains "-h：写明「禁止重试」" "$out" "禁止重试"
contains "-h：退出码 4（少提交）也写明禁止重试" "$out" "4 ⚠️"
contains "-h：说明退出码 1 是「仓库没有任何改动」" "$out" "仓库**没有任何改动**"
not_contains "-h：不把 shell 代码当文档打出来" "$out" "set -uo pipefail"

# ═══════════ 汇总 ═══════════════════════════════════════════════════════════
printf '\n%s\n' "────────────────────────────────────────────────────────────"
printf 'PASS %d / FAIL %d\n' "$PASS" "$FAIL"
if [ "$FAIL" -gt 0 ]; then
  printf '\n失败项：\n'
  for n in "${FAILED_NAMES[@]}"; do printf '  ✗ %s\n' "$n"; done
  exit 1
fi
exit 0
