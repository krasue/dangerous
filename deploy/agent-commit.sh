#!/usr/bin/env bash
#
# deploy/agent-commit.sh —— 共享 worktree 下的「只提交我点名的文件」提交器
#
# ─────────────────────────────────────────────────────────────────────────────
# 这个脚本解决什么
# ─────────────────────────────────────────────────────────────────────────────
# 多个 agent 在同一个 worktree 里干活时，**index 是共享的**。这带来两个方向相反的事故，
# 而且它们的失败者不是同一个人：
#
#   A. 带走别人的：`git commit` 不带 pathspec 会提交整个 index。别人的 `git add` 只要
#      在你之前发生，他的改动就会跟着你的提交进库，而 commit message 是你的。
#      （本仓库真实发生过：一条 `docs(skill)` 提交里躺着 1009 行别人的 CLI 实现。）
#
#   B. 丢掉自己的：`git commit --only <path>` 按路径取**工作区内容**、忽略 index 其余，
#      所以它修好了 A；但如果这个文件「已暂存版本 ≠ 工作区版本」（`git add -p` 挑过
#      hunk 之后又改了一次），`--only` 会用工作区内容**静默顶掉**你精心挑的暂存版本。
#      已暂存的那个版本不可恢复。
#
# 本脚本 = A 的修法（一律 `--only`）+ B 的前置拦截（两列都非空就拒绝）+ 事后自检（多与少两侧都查）。
#
# ─────────────────────────────────────────────────────────────────────────────
# 判定规则（为什么是「两列都非空」）
# ─────────────────────────────────────────────────────────────────────────────
# `git status --porcelain` 的 XY 两列：X = index 相对 HEAD，Y = 工作区相对 index。
# 「有已暂存内容可能被顶掉」⇔ X≠' ' 且 Y≠' '（即 `MM` / `AM` 这类），所以：
#
#   XY      本文件会丢内容？  别人会顺手带走它？  处理
#   MM      ✅              ——                拒（已暂存版本会被顶掉）
#   AM      ✅              ——                拒
#   A␣      无              ⚠️ 会             放行 + 提示（见下）
#   ␣A      无              不会              放行（`-N` 占位是 0 字节，没内容可丢）
#   M␣      无              不会              放行
#   D␣/␣D   无              ——                放行（删除）
#   ??      ——              ——                先 `git add -N` 再放行
#
# `A␣` 那一格为什么只提示、不拦截——这是实测结论，不是猜的（同一份仓库里各测一次）：
#
#   ` A`（`git add -N`，index 里 0 字节）→ 别人执行普通 `git commit`：
#        报 `no changes added to commit`，**exit=1**，这个文件进库次数 = 0。
#   `A `（`git add` 过，index 里有内容）→ 别人执行普通 `git commit`：
#        **exit=0**，那一笔里包含 `a.txt n.sh`，这个文件进库次数 = 1。
#
# 也就是说：`-N` 对共享 index 是「没有影响」；`git add` 是「把东西摆在了别人伸手就能拿到的地方」。
# 但 `A␣` 被扫走**不丢内容**（我的工作区还在，代码照样进库了，丢的只是 commit message 的归属），
# 按下面的判据属于「信息不对称」而不是「不可恢复损失」，所以只提示。
# 这条也是「为什么本脚本只用 `git add -N`、从不用 `git add`」的实测依据。
#
# ⚠️ 规则本来写成「Y 列非空就拒」，那是错的：新建文件 `git add -N` 之后是 `␣A`，
#    Y 列非空但 index 里只是 0 字节占位（`git cat-file -p :f | wc -c` → 0），
#    没有任何内容可被顶掉。照那个写法，**脚本第一次提交自己就会把自己拒掉**。
#    这条错误的成因是「只在一种输入形态上验过，就把它说成了规则」——所以下面的
#    selftest 对每种 XY 都单独建一个仓库跑，而不是在一个仓库里连着跑。
#
# ─────────────────────────────────────────────────────────────────────────────
# 为什么 `??` 要 `-N` 而不能直接提交
# ─────────────────────────────────────────────────────────────────────────────
# `git commit --only brand-new.sh` 对 untracked 文件会直接报
# `error: pathspec 'brand-new.sh' did not match any file(s) known to git` 并退出 1。
# `-N`（intent-to-add）在 index 里放 0 字节占位，让路径「已被 git 知道」，同时
# **不往 index 里塞内容**——别人整 index 提交时也没东西可扫（实测 `git commit` 会
# 报 `no changes added to commit` 并拒绝）。所以 `-N` 是对共享 index 影响最小的写法。
#
# ─────────────────────────────────────────────────────────────────────────────
# 「告知」与「拦截」是两件事
# ─────────────────────────────────────────────────────────────────────────────
# index 里有别人 staged 的文件时，脚本**只告知、不拦截**：`--only` 本来就不会带走它，
# 拦下来等于替人做决定（他可能正是想「先放着，等会儿单独提交」）。反过来，B 类
# （自己的暂存会被顶掉）必须拦截——因为它会**静默丢数据**，事后无法恢复。
# 判据：会造成不可恢复损失的 → 拦；只是信息不对称的 → 告知。
#
# ─────────────────────────────────────────────────────────────────────────────
# 用法
# ─────────────────────────────────────────────────────────────────────────────
#   deploy/agent-commit.sh -m "提交信息" -- 路径 [路径...]
#   deploy/agent-commit.sh -F 信息文件   -- 路径 [路径...]
#   deploy/agent-commit.sh --check       -- 路径 [路径...]   # 只做检查，不提交
#
# 路径可以是文件或目录；目录会展开成它下面「有改动」的文件。`--` 之后一律当路径，
# 所以路径以 `-` 开头也安全。
#
# 退出码：0 成功。
#         1 被拒绝（有明确原因，仓库**没有任何改动**，改完可以放心重跑）。
#         3 ⚠️ **已经提交成功**（HEAD 已前进），但这一笔里**多**了不属于目标的文件。
#         4 ⚠️ **已经提交成功**（HEAD 已前进），但你点名的文件**少**了（没全部进这一笔）。
#           3 和 4 都不是失败，是「仓库已经被改动了」。**禁止重试本命令** —— 重试会产生
#           第二个重复提交。它们不是「刚才没成功」，而是「成功了，但成功的东西不对」。
#           任何 `set -e` 的调用方、任何 `if ! ./agent-commit.sh …; then 重试; fi` 的写法，
#           在退出码 3/4 上都会做错事，所以这段话写在三个地方：这里、自检失败的横幅第一行、
#           以及调用示例旁边。
#
# 调用示例（脚本里已经写好，请直接抄）：
#   deploy/agent-commit.sh -m "fix(skill): 修 image-save 越界提示" -- skills/dangerous-im/SKILL.md
#
#   ⚠️ 退出码 3 时**不要重试**。输出里第一行会写「已提交成功（HEAD 已前进）」，看到这行
#      就去 `git show --stat HEAD` 人工核对，而不是再跑一遍本命令。
#
# ─────────────────────────────────────────────────────────────────────────────
# 它兜不住什么（不要高估）
# ─────────────────────────────────────────────────────────────────────────────
# 只兜得住「按本脚本提交的人」。手动 `git commit` 照样能扫走别人的 staged 改动。
# 所以落地后要让**本脚本成为最省事的提交方式**（写进 README / 团队约定），
# 否则老路径更省事，就会赢 —— 消除选项的最后一公里是「新路径必须比老路径省事」。
# 真正的结构性修法是每个 agent 独立 `git worktree`（独立 index + 独立工作区），
# 本脚本是共享 worktree 下的过渡手段。

set -uo pipefail

prog=$(basename "$0")

die() {
  printf '%s: %s\n' "$prog" "$*" >&2
  exit 1
}

warn() {
  printf '%s: %s\n' "$prog" "$*" >&2
}

usage() {
  # 只打印「用法」这一节注释，到文件头结束的空行为止。
  # 原来的写法是 `/^# 用法$/,$p`（打印到文件末尾），会把下面的 shell 代码一起吐出来——
  # `-h` 输出里混进 `set -uo pipefail` 这种事，读的人会以为是文档。
  sed -n '/^# 用法$/,/^$/p' "$0" | sed 's/^# \{0,1\}//'
}

# ── 参数 ────────────────────────────────────────────────────────────────────
msg=""
msg_file=""
check_only=0
paths=()

while [ $# -gt 0 ]; do
  case "$1" in
    -m)
      [ $# -ge 2 ] || die "-m 需要一个参数"
      msg=$2; shift 2 ;;
    -F)
      [ $# -ge 2 ] || die "-F 需要一个参数"
      msg_file=$2; shift 2 ;;
    --check) check_only=1; shift ;;
    -h|--help) usage; exit 0 ;;
    --)
      shift
      while [ $# -gt 0 ]; do paths+=("$1"); shift; done ;;
    -*)
      die "未知选项：$1（路径请放在 -- 之后，否则会被当成选项）" ;;
    *)
      paths+=("$1"); shift ;;
  esac
done

if [ ${#paths[@]} -eq 0 ]; then
  die "没有给路径。用法：$prog -m \"信息\" -- 路径 [路径...]（路径必须显式列出，不接受「全部」）"
fi

# ── 环境检查 ────────────────────────────────────────────────────────────────
git rev-parse --git-dir >/dev/null 2>&1 || die "当前目录不在 git 仓库里"

# 用绝对路径：下面的中间态检查按 "$git_dir/$marker" 拼路径，相对路径（`--git-dir`
# 在仓库子目录里可能返回相对值）会让它在子目录下失效——而「检查悄悄失效」比没有检查更糟。
git_dir=$(git rev-parse --absolute-git-dir 2>/dev/null || git rev-parse --git-dir)

# 合并/变基/拣选中间态下 `--only` 的语义会变得难以预料，直接拒绝。
for marker in MERGE_HEAD CHERRY_PICK_HEAD REVERT_HEAD; do
  if [ -e "$git_dir/$marker" ]; then
    die "仓库正处于合并/拣选/回滚中间态（$marker 存在）。先完成或中止它，再提交。"
  fi
done
if [ -d "$git_dir/rebase-merge" ] || [ -d "$git_dir/rebase-apply" ]; then
  die "仓库正处于变基中间态。先完成或中止 rebase，再提交。"
fi

if [ $check_only -eq 0 ]; then
  if [ -z "$msg" ] && [ -z "$msg_file" ]; then
    die "没有提交信息。用 -m \"信息\" 或 -F 文件"
  fi
  if [ -n "$msg_file" ]; then
    [ -f "$msg_file" ] || die "信息文件不存在：$msg_file"
    [ -s "$msg_file" ] || die "信息文件是空的：$msg_file"
  else
    # 只有空白字符也算空
    [ -n "$(printf '%s' "$msg" | tr -d '[:space:]')" ] || die "提交信息是空的"
  fi
fi

# ── 收集目标路径的状态 ──────────────────────────────────────────────────────
# -z：路径不做引号转义，配合 read -d '' 处理含空格/换行的路径
# --no-renames：重命名在 -z 下会输出「新路径\0旧路径」两段，避开它免得解析歧义
status_of() {
  git status --porcelain -z --no-renames --untracked-files=all -- "$@" 2>/dev/null
}

# 1) untracked 先 -N，让 --only 认这个路径（见文件头说明）
added_intent=()
while IFS= read -r -d '' entry; do
  [ -n "$entry" ] || continue
  x=${entry:0:1}
  p=${entry:3}
  if [ "$x" = "?" ]; then
    if git add -N -- "$p" 2>/dev/null; then
      added_intent+=("$p")
    else
      die "无法把 untracked 文件登记进 index（git add -N 失败）：$p"
    fi
  fi
done < <(status_of "${paths[@]}")

# 2) 重新取状态（-N 之后 ?? 会变成 ` A`），逐条判断
targets=()
refused=()
# `A␣`：已经「带内容」进了共享 index 的新文件 —— 不拦，但必须说出来（见文件头判定表）
leaky=()
while IFS= read -r -d '' entry; do
  [ -n "$entry" ] || continue
  x=${entry:0:1}
  y=${entry:1:1}
  p=${entry:3}
  targets+=("$p")
  # B 类：index 与工作区都有内容 → --only 会顶掉已暂存版本
  if [ "$x" != " " ] && [ "$y" != " " ] && [ "$x" != "?" ]; then
    refused+=("$p (status ${x}${y})")
  fi
  # 「别人会顺手带走」的那一格：X=A（index 里有内容）、Y=空格（工作区与 index 一致）
  if [ "$x" = "A" ] && [ "$y" = " " ]; then
    leaky+=("$p")
  fi
done < <(status_of "${paths[@]}")

if [ ${#refused[@]} -gt 0 ]; then
  {
    printf '%s: 拒绝提交 —— 下面这些文件「已暂存版本会被顶掉」：\n' "$prog"
    for r in "${refused[@]}"; do printf '    %s\n' "$r"; done
    printf '\n'
    printf '  原因：本脚本用 `git commit --only`，它按路径取**工作区内容**、忽略 index。\n'
    printf '        这些文件的 index 里有一份和当前工作区不同的版本（典型来源：`git add -p`\n'
    printf '        挑过 hunk 之后又改了文件），一旦提交，那份已暂存版本会被静默丢弃且无法恢复。\n'
    printf '\n'
    printf '  两条出路，二选一：\n'
    printf '    1) 想提交「已暂存的那份」→ 用不带 pathspec 的 `git commit`：\n'
    printf '         git commit -m "..."\n'
    printf '       （这是提交部分暂存的唯一方式；先用 `git diff --cached --name-only` 确认 index 里\n'
    printf '        只有你自己的文件，否则会带走别人的。）\n'
    printf '    2) 想提交「工作区当前内容」→ 先放弃暂存版本，再用本脚本：\n'
    printf '         git restore --staged -- <文件>\n'
    printf '         %s -m "..." -- <文件>\n' "$prog"
    printf '\n'
    printf '  没有第三条路：既提交部分 hunk、又用 --only 隔离别人的 index，命令层面做不到。\n'
    printf '  要两者兼得只能用独立 worktree（git worktree add），那是基础设施层面的决定。\n'
  } >&2
  exit 1
fi

if [ ${#targets[@]} -eq 0 ]; then
  die "这些路径都没有改动：${paths[*]}（没有任何东西可提交）"
fi

# 3) 逐个原始参数确认「确实有改动」，没改动的大声说出来（否则会被静默忽略）
unchanged=()
for p in "${paths[@]}"; do
  if [ -z "$(status_of "$p")" ]; then
    unchanged+=("$p")
  fi
done
if [ ${#unchanged[@]} -gt 0 ]; then
  warn "这些路径没有改动，已忽略：${unchanged[*]}"
fi

if [ ${#leaky[@]} -gt 0 ]; then
  {
    printf '%s: 提示 —— 这些目标文件已经「带内容」进了共享 index（A␣）：\n' "$prog"
    for f in "${leaky[@]}"; do printf '    %s\n' "$f"; done
    printf '  别人下一次普通 `git commit`（不带 pathspec）会把它们顺手带走，commit message 是他的。\n'
    printf '  实测过的差别就在这一格：`git add` 过的新文件会被整 index 提交扫走（进库 1 次），\n'
    printf '  而 `git add -N` 的 0 字节占位不会（对方 `git commit` 直接报 `no changes added to commit`）。\n'
    printf '  本脚本自己只用 `-N`，所以这个状态不是它造成的——但既然看见了就要说。\n'
    printf '  不影响本次提交（`--only` 只取你点名的路径）。这只是提示，不是错误。\n'
  } >&2
fi

# ── 告知（不拦截）：index 里还有别人的东西 ──────────────────────────────────
in_targets() {
  local needle=$1 t
  for t in "${targets[@]}"; do
    [ "$t" = "$needle" ] && return 0
  done
  return 1
}

foreign=()
while IFS= read -r -d '' p; do
  [ -n "$p" ] || continue
  if ! in_targets "$p"; then
    foreign+=("$p")
  fi
done < <(git diff --cached --name-only -z 2>/dev/null)

if [ ${#foreign[@]} -gt 0 ]; then
  {
    printf '%s: 提示 —— index 里还有这些不是你这次要提交的文件（不会被带走）：\n' "$prog"
    for f in "${foreign[@]}"; do printf '    %s\n' "$f"; done
    printf '  它们会原样留在暂存区。这是提示，不是错误。\n'
  } >&2
fi

# ── --check 到此为止 ────────────────────────────────────────────────────────
if [ $check_only -eq 1 ]; then
  {
    printf '%s: 检查通过，可以提交。目标文件：\n' "$prog"
    for t in "${targets[@]}"; do printf '    %s\n' "$t"; done
    [ ${#added_intent[@]} -gt 0 ] && printf '  （其中 %d 个是 untracked，已 git add -N 登记）\n' "${#added_intent[@]}"
    printf '  未提交（--check 模式）。\n'
  } >&2
  exit 0
fi

# ── 提交 ────────────────────────────────────────────────────────────────────
tmp_msg=""
cleanup() { [ -n "$tmp_msg" ] && rm -f "$tmp_msg"; }
trap cleanup EXIT INT TERM

if [ -n "$msg_file" ]; then
  commit_msg_args=(-F "$msg_file")
else
  tmp_msg=$(mktemp "${TMPDIR:-/tmp}/agent-commit-msg.XXXXXX") || die "无法创建临时文件"
  printf '%s\n' "$msg" > "$tmp_msg"
  commit_msg_args=(-F "$tmp_msg")
fi

if ! git commit --only -q "${commit_msg_args[@]}" -- "${targets[@]}"; then
  # 措辞要准：untracked 文件已经被 `git add -N` 登记过，说「未被修改」是撒谎。
  if [ ${#added_intent[@]} -gt 0 ]; then
    die "git commit --only 失败（上面是 git 自己的输出）。注意：${#added_intent[@]} 个 untracked 文件已被 \`git add -N\` 登记为 0 字节占位，内容未受影响。"
  fi
  die "git commit --only 失败（上面是 git 自己的输出）。暂存区与工作区未被修改。"
fi

head_sha=$(git rev-parse --short HEAD)

# ── 事后自检：进库的必须正好是这些文件 ─────────────────────────────────────
# 不信任 --only 的语义，用「进库的文件集合」反查。这一步存在的理由是：整个脚本的
# 价值就在「不多不少」，而「不多」只能靠事后核对来保证。
committed=()
# 两个 flag 各对应一次「自检悄悄失效」，第三个（--no-renames）只是固定输出形状：
#   --root        根提交（没有父）时 `diff-tree HEAD` **什么都输出**，committed 会是空数组，
#                 于是 extra 必然为空、自检通过、退出 0。而「新仓库的第一次提交」正是本脚本
#                 自举的形态，这个洞踩在自检侧最危险（实测：无 --root 输出为空，有 --root 才对）。
#   --no-renames  ⚠️ 我先写了「不加它改名会被漏报」，**实测是错的**：`--name-only` 在改名时
#                 新旧两个名字都会列出来（`git mv b.txt c.txt` → `b.txt|c.txt|`），
#                 `diff.renames=true` 也一样。所以它不是 missing 检查的前提，只是让输出形状
#                 不随用户的 diff.renames 配置漂移（将来若换成 --name-status，rename 会多一个
#                 状态令牌）。理由写在注释里就得是量过的那个，不能是听起来顺的那个。
#   -z            路径含空格/换行/引号都不做转义，和上面 status_of 用同一套解析。
while IFS= read -r -d '' p; do
  [ -n "$p" ] || continue
  committed+=("$p")
done < <(git diff-tree --no-commit-id --name-only -r --root --no-renames -z HEAD 2>/dev/null)

extra=()
in_committed() {
  local needle=$1 c
  for c in "${committed[@]}"; do
    [ "$c" = "$needle" ] && return 0
  done
  return 1
}
for c in "${committed[@]}"; do
  if ! in_targets "$c"; then extra+=("$c"); fi
done

if [ ${#extra[@]} -gt 0 ]; then
  {
    # 第一行必须写**结果**，不能写状态：退出码 3 是「成功了，但成功的东西不对」。
    # 写「自检失败」会让 `set -e` 的调用方和重试循环以为「刚才没成功」，于是再提交一次。
    printf '%s: ⚠️  已提交成功（HEAD 已前进），但提交内容与目标不一致。请勿重试本命令。\n' "$prog"
    printf '\n'
    printf '  提交 %s 已经生成（这一笔无法安全回滚别人的工作），里面多出了这些不属于目标的文件：\n' "$head_sha"
    for e in "${extra[@]}"; do printf '    %s\n' "$e"; done
    printf '\n'
    printf '  ⚠️ 退出码是 3，但仓库**已经被改动**了 —— 重试会产生第二个重复提交。\n'
    printf '     现在要做的是人工核对，不是再跑一遍：\n'
    printf '       git show --stat --oneline %s\n' "$head_sha"
    printf '       git log --oneline -5\n'
    printf '\n'
    printf '  出现这种情况说明 `git commit --only` 的语义与脚本假设不一致，脚本需要更新。\n'
  } >&2
  exit 3
fi

# ── 自检的另一半：点名了却没进库 ────────────────────────────────────────────
# 上面的 extra 只查「多」，这一半查「少」。缺了它，「不多不少」就只落实了「不多」：
# `git commit --only a.txt b.txt` 在「只有 b.txt 有改动」时**退出码 0**、只提交 b.txt，
# 一声不响（实测）。脚本自己不会走到这一步（无改动的路径进不了 targets，会被 warn 掉），
# 但共享 worktree 里有一万个理由让它在 status 之后、commit 之前变一次——最典型的是
# **别人正好把同一批文件提交走了**：那时 --only 看到没有 diff，就少提交，且不报错。
# 这一条不是为今天的 git 写的，是为「--only 语义哪天变了」写的（自检存在的全部理由）。
missing=()
for t in "${targets[@]}"; do
  if ! in_committed "$t"; then missing+=("$t"); fi
done

if [ ${#missing[@]} -gt 0 ]; then
  {
    printf '%s: ⚠️  已提交成功（HEAD 已前进），但你点名的文件没全部进这一笔。请勿重试本命令。\n' "$prog"
    printf '\n'
    printf '  提交 %s 里缺这些文件：\n' "$head_sha"
    for m in "${missing[@]}"; do printf '    %s\n' "$m"; done
    printf '  实际进库 %d 个：\n' "${#committed[@]}"
    for c in "${committed[@]}"; do printf '    %s\n' "$c"; done
    printf '\n'
    printf '  常见原因：这些文件恰好在「读 status」和「提交」之间被别人提交走了（共享 worktree），\n'
    printf '  或者 `git commit --only` 的行为变了。**先核对再动手**：\n'
    printf '       git show --stat --oneline %s\n' "$head_sha"
    printf '       git log --oneline -5\n'
    printf '  ⚠️ 退出码是 4，但仓库已经被改动 —— 重试会产生第二个重复提交。\n'
    printf '     如果文件确实已经被别人提交进库了，这里什么都不用做，只是告知你归属变了。\n'
  } >&2
  exit 4
fi

printf '%s: 已提交 %s  %d 个文件：\n' "$prog" "$head_sha" "${#committed[@]}"
for c in "${committed[@]}"; do printf '    %s\n' "$c"; done
if [ ${#foreign[@]} -gt 0 ]; then
  printf '  （另有 %d 个别人的暂存文件未受影响，仍在暂存区）\n' "${#foreign[@]}"
fi
exit 0
