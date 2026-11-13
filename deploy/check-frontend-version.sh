#!/usr/bin/env bash
# 读取前端产物里的「版本哨兵 meta」，并可选地与期望版本比对（v0.44.0）。
#
# 用法: ./deploy/check-frontend-version.sh <index.html 路径> [期望版本]
#
# 输出:
#   stdout  一行，从 meta 里读到的版本（读不到时为空）
#   stderr  失败时的人话诊断
#
# 退出码（调用方按码分叉，不要靠解析文案）:
#   0  读到版本，且（给了期望版本时）与期望一致
#   2  参数错误 / 文件不存在
#   3  没有 `<meta name="dangerous-version" ...>` —— 可能是 dist 用旧 vite.config
#      构建的，也可能是读到了正在被构建写入的半成品（见下），脚本分辨不出，只说现象
#   4  meta 存在但没有 content —— 标签形状不对
#   5  读到了，但与期望版本不一致
#   6  版本这侧没问题，但**产物与源不符 / 源不可复现**：
#      · `public/**` 与 `dist/**` 的文件清单或内容不一致（改了源没重建、dist 被手改、
#        或源删了而 dist 残留）；
#      · `public/**` 里有未入库文件（它不会进 git archive，快照里根本没有 ——
#        本地能跑、目标机不能，等于「不可复现」）。
#      与 5 是两个不同事实：5 是 index.html 里的版本号，6 是文件树本身。
#
# ── 为什么单独成一个脚本 ────────────────────────────────────────────
# 同一份判据要跑在**三个**地方，而它们各自的时间点决定了能救回什么：
#   · make-release.sh   打 tag **之前** —— 唯一「错了也不用再发一版」的位置；
#   · check-live.sh 4c  部署机上、切软链**之后** —— 最后一道闸；
#   · 手工排查          「这个 dist 到底是哪一版构建的？」
#
# 判据抄两份必然分叉（本项目已经因为「两套判据」返工过多次），所以只保留这一处
# 实现。两边的文案各自写，判据都从这里来。
#
# ── 那个必须避开的坑 ──────────────────────────────────────────────
# 🔴 **不能**用 `grep dangerous-version` 取版本：dist/index.html 里还有
#    `#dangerous-version-banner` 的 CSS，以及解释「这条 meta 从哪来」的说明注释。
#    按裸关键词取会先命中它们，读出一个空版本 —— 而空版本在「只判空/非空」的
#    调用方眼里等于「字段缺失」，于是错误信息会指向完全错误的方向。
#    vite 插件自己踩过同一个坑：它的幂等判据必须写成
#    `html.indexOf('<meta name="dangerous-version" content')`。
#
#    这里先用 `<meta[^>]*name="dangerous-version"[^>]*>` 定位**整条标签**
#    （`[^>]*` 保证不跨标签、也不会吃到注释里的散文），再从中取 content。
#    属性顺序变了、多了别的属性都不受影响。
#
# 🔴 但有一类**残留歧义**必须写在这里，别指望判据自己解决：注释里如果出现
#    **字面标签形状**，它在 grep 眼里和真标签完全一样 —— 只有 HTML 解析器才能分辨，
#    而本脚本故意不引入解析器（部署机上不能指望有）。
#    两种具体形态，方向不同，都要知道：
#      (i) `<!-- <meta name="dangerous-version"> 说明 -->`（没有 content）
#          ⇒ 与「真写了一个没有 content 的 meta」不可分辨。
#      (ii) `<!-- <meta name="dangerous-version" content="v0.11.1"> 旧例子 -->`
#          ⇒ 与「真的有一条旧 meta」不可分辨，会把注释里那个**不属于本次构建的版本**
#            读出来（症状是 exit 5：报「dist 没跟着重建」，而真正原因是命中了注释）。
#    处置办法分两层：
#      1. **带 content 的候选优先**（见下面第 1 步）。所以「注释在前、真 meta 在后」
#         这种形态**不会**被误判 —— 这一条是实质修复：之前用 head -n 1 取第一条，
#         一句写在 head 里的注释就能把一次合法发布判红。
#      2. 一个带 content 的候选都没有时，退回 exit 4，并把命中的片段**原样打印**，
#         文案只说「读不到 content、可能命中的是一句注释」，不断言原因。
#
#    形态 (ii) 是 (i) 的子集、更窄，没有为它再加分支（例如再猜一条「取最后一条候选」）：
#    那会把判据押在「真 meta 一定在文件末尾」这条位置假设上，而且方向更危险 ——
#    万一最后一条候选是注释，就会读出一个**恰好等于期望版本**的假值，把一次真错配
#    判成绿（假绿比假红糟得多）。宁可假红、也不要假绿。
#
# 🔴 还有一条**不是判据问题**的坑，实测撞到过，务必别照着 exit 3 的文案去改
#    vite.config：本脚本是「读文件」，不负责「等文件写完」。如果它恰好在
#    `npm run build` 正在写 dist/index.html 的那几百毫秒里跑，会读到半成品
#    （插件还没把 meta 注进去），于是 exit 3 —— 和「dist 是用旧 vite.config
#    构建的」完全同一个出口。
#    实测（v0.44.0）：17:50:01 构建落盘，此前读是旧的 v0.43.0，紧接着读一次是
#    exit 3，同一命令几秒后重读是 v0.44.0 / exit 0。三次调用之间没有任何代码变更。
#    所以：**别在有构建在跑的时候手工跑它**；真要排查就用退出码 + `stat` 看 mtime。
#    两处自动调用点都没有这个竞态（make-release.sh 是 `npm run build` **之后**才调，
#    check-live.sh 跑的是已定格的 release 快照），所以不为它加「等文件稳定」的
#    轮询分支：那会让「真·旧构建」也变成要等一会儿才判红，把确定性判据换成时序判据。
#    这里的取舍和前文一致：宁可假红（多看一眼 mtime 就能解释），不要假绿。
#
#    「取最后一条候选」到底会错成什么样，有一个很现实的形态（发版备忘写法）：
#        真 meta 是旧的 v0.43.0（**忘了重建 dist**），而正文注释里写着目标版本：
#
#            <meta name="dangerous-version" content="v0.43.0" />
#            </head><body>
#            <!-- 发版前记得改成 <meta name="dangerous-version" content="v0.44.0"> -->
#
#        期望 v0.44.0 时：
#          · 取第一条（本脚本）→ 读到 v0.43.0 → exit 5 → **假红**，卡住发布，有人来看；
#          · 取最后一条        → 读到 v0.44.0 → 判绿 → **假绿**：一次真错配（dist
#            没重建、用户会永远看到更新横幅）被放行。
#        也就是说 tail 会专门放过**最该拦的那一种**错配。这条判据的整个存在意义
#        就是拦它，所以宁可假红。
#
#    这两种形态在这套仓库里都够不着：web/scripts/version-meta.selftest.ts 有一条
#    断言要求产物里 `<meta name="dangerous-version"` 恰好出现 1 次 —— 注释里再写一次
#    （无论带不带 content）会让计数变 2，`npm run build` 当场就红。
#    换句话说：**标签形状的唯一性由前端构建期保证，本脚本只负责读**。
set -uo pipefail

HTML="${1:-}"
EXPECT="${2:-}"

if [[ -z "$HTML" ]]; then
  echo "用法: check-frontend-version.sh <index.html> [期望版本]" >&2
  exit 2
fi
if [[ ! -f "$HTML" ]]; then
  echo "文件不存在：$HTML" >&2
  exit 2
fi

CANDIDATES="$(grep -oE '<meta[^>]*name="dangerous-version"[^>]*>' "$HTML" 2>/dev/null || true)"

# 第 1 步：优先取「带 content」的那条候选。属性顺序无关 —— 先把整条标签取出来，
# 再看它里面有没有 `content="`。这样注释里的字面标签（没有 content）不会抢在前面。
META_FRAG="$(printf '%s\n' "$CANDIDATES" | grep -F 'content="' | head -n 1 || true)"

# 第 2 步：一条带 content 的都没有 —— 区分「根本没有 meta」与「有标签但读不到 content」。
if [[ -z "$META_FRAG" ]]; then
  BARE_FRAG="$(printf '%s\n' "$CANDIDATES" | head -n 1 || true)"
  if [[ -z "$BARE_FRAG" ]]; then
    echo "读不到 <meta name=\"dangerous-version\" ...>：产物里没有这条标签" >&2
    echo "后果：前端版本哨兵会静默不工作，用户永远看不到「有新版本」横幅" >&2
    echo "（可能是旧 vite.config 构建的 dist，也可能只是文件正在被构建写入；脚本只报现象，不下结论）" >&2
    exit 3
  fi
  echo "命中的标签里读不到 content=\"...\"：${BARE_FRAG}" >&2
  echo "（可能真的写了没有 content 的 meta，也可能只是注释里的字面标签；两者 grep 分不出）" >&2
  exit 4
fi

META_V="$(printf '%s' "$META_FRAG" | sed -n 's/.*content="\([^"]*\)".*/\1/p')"
if [[ -z "$META_V" ]]; then
  # 带 content=" 却抽不出值，只可能是 content="" 这种空值。
  echo "meta 的 content 是空值：${META_FRAG}" >&2
  exit 4
fi

printf '%s\n' "$META_V"

if [[ -n "$EXPECT" && "$META_V" != "$EXPECT" ]]; then
  echo "前端产物版本=${META_V} ≠ 期望=${EXPECT}" >&2
  exit 5
fi

# ── 产物里的静态资源必须与源一致（v0.45.0，退出码 6）────────────────────
# 背景：`web/public/**` 里的每一份文件，构建期都会被原样拷进 `dist/**`
# （vite 的 publicDir 默认行为）。此前**没有任何判据**比对这两棵树，于是
# 「改了 public 却没重建」只能靠人记得 —— v0.44.0 的 sw.js 就是这样：那次恰好
# 记得重建了，靠的是人，不是门禁。
#
# 🔴 为什么这条必须在**这里**、而不是构建链里（`version-meta.selftest.ts`）：
#    那个脚本跑在 `vite build` **之后**，`dist` 刚由 vite 从 `public` 拷出来，
#    此刻比对 `dist/sw.js == public/sw.js` **恒为真** —— 它测的是「vite 会不会
#    拷文件」，不是「两份有没有漂移」。一条永远绿的判据比没有更糟：它占着一个
#    「有人看着」的位置。
#    能红的时机只有一个：**dist 已冻结、但源码变了**，也就是打 tag 之前这一刻。
#    判据要能红，前提是存在一个「该做但可能没做」的时刻 —— 构建链里没有那个时刻。
#
# 判据分两段，缺一段就会漏：
#   ① 路径集合相等：`dist` 去掉 `index.html` 与 `assets/` 之后，应恰好等于
#      `public` 的全集。只做 ② 会漏「从 public 删了一个文件、但 dist 没重建」——
#      那个多出来的产物文件**没有源对手**，逐文件循环根本不会经过它。
#   ② 逐字节相等。**禁止用字节数代替**：`（v0.14.0）`→`（v0.44.0）` 都是 6 字节，
#      长度保持型改动是这里最高危的输入（版本号恰好就是这种改动）。
#
# 前置条件（team-lead 定）：源文件本身必须都入库，否则「产物可复现」不成立。
#   在仓库里（有 .git）先查这个；快照里没有 .git（git archive 不带），此时无法
#   判「有没有入库」，打一行 ○ 说明后**跳过那一半**，但内容比对照做。
WEB_ROOT="$(cd "$(dirname "$HTML")/.." 2>/dev/null && pwd || true)"
SW_PUB="${WEB_ROOT}/public"
SW_DIST="${WEB_ROOT}/dist"

# 一句话诊断构造器：**退出码 6 的字面量只在这里出现一次**，调用方不要抄。
_res_mismatch() { # <明细>
  echo "产物里的静态资源与源不符（public/** ↔ dist/**）：$1" >&2
  echo "后果：用户拿到的是旧 sw.js / 旧 manifest.json —— 安装入口可能消失、" >&2
  echo "      可安装性判据读到错的图标，而页面不会有任何报错。" >&2
  echo "修法：先 (cd web && npm ci && npm run build)，**别手改 dist**。" >&2
  exit 6
}

if [[ -z "$WEB_ROOT" || ! -d "$SW_PUB" ]]; then
  echo "○ 没有 web/public/（源码不在这次比对里），跳过静态资源一致性" >&2
elif [[ ! -d "$SW_DIST" ]]; then
  echo "○ 没有 web/dist/（产物不在这次比对里），跳过静态资源一致性" >&2
else
  PUB_LIST="$(cd "$SW_PUB" && find . -type f | sed 's|^\./||' | LC_ALL=C sort)"
  DIST_STATIC="$(cd "$SW_DIST" && find . -type f | sed 's|^\./||' \
    | grep -v '^index\.html$' | grep -v '^assets/' | LC_ALL=C sort)"

  # ── 前置：源文件是否都入库（只在仓库里判）──
  REPO_TOP="$(cd "${WEB_ROOT}/.." 2>/dev/null && pwd || true)"
  if [[ -n "$REPO_TOP" && -d "${REPO_TOP}/.git" ]] && command -v git >/dev/null 2>&1; then
    UNTRACKED=""
    while IFS= read -r _rel; do
      [[ -z "$_rel" ]] && continue
      if ! git -C "$REPO_TOP" ls-files --error-unmatch -- "web/public/${_rel}" >/dev/null 2>&1; then
        UNTRACKED="${UNTRACKED}${_rel}"$'\n'
      fi
    done < <(printf '%s\n' "$PUB_LIST")
    if [[ -n "$UNTRACKED" ]]; then
      echo "public/ 里有未入库文件，产物不可复现：" >&2
      printf '%s' "$UNTRACKED" | sed 's/^/    /' >&2
      echo "⇒ 未入库的源文件不会进 git archive，快照里就没有它，而本地 dist 里有 ——" >&2
      echo "  这台机器上和目标机上的产物不是同一份。先 git add 并提交。" >&2
      exit 6
    fi
  else
    echo "○ 没有 .git（快照形态）或没有 git：跳过「源文件是否入库」那一半，仍比对内容" >&2
  fi

  # ── ① 路径集合 ──
  if [[ "$PUB_LIST" != "$DIST_STATIC" ]]; then
    _detail=""
    _only_pub="$(comm -23 <(printf '%s\n' "$PUB_LIST") <(printf '%s\n' "$DIST_STATIC") 2>/dev/null || true)"
    _only_dist="$(comm -13 <(printf '%s\n' "$PUB_LIST") <(printf '%s\n' "$DIST_STATIC") 2>/dev/null || true)"
    if [[ -n "$_only_pub" ]]; then
      _detail="${_detail}dist 里缺：$(printf '%s' "$_only_pub" | tr '\n' ' ')"
    fi
    if [[ -n "$_only_dist" ]]; then
      _detail="${_detail}dist 里多：$(printf '%s' "$_only_dist" | tr '\n' ' ')"
    fi
    _res_mismatch "${_detail:-文件清单对不上}"
  fi

  # ── ② 逐字节 ──
  DIFF_LIST=""
  while IFS= read -r _rel; do
    [[ -z "$_rel" ]] && continue
    if ! cmp -s "${SW_PUB}/${_rel}" "${SW_DIST}/${_rel}"; then
      DIFF_LIST="${DIFF_LIST}${_rel}"$'\n'
    fi
  done < <(printf '%s\n' "$PUB_LIST")
  if [[ -n "$DIFF_LIST" ]]; then
    _res_mismatch "内容不同：$(printf '%s' "$DIFF_LIST" | tr '\n' ' ')"
  fi
fi

exit 0
