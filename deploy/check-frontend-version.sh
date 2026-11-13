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
#   3  没有 `<meta name="dangerous-version" ...>` —— dist 是用旧 vite.config 构建的
#   4  meta 存在但没有 content —— 标签形状不对
#   5  读到了，但与期望版本不一致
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

META_FRAG="$(grep -oE '<meta[^>]*name="dangerous-version"[^>]*>' "$HTML" 2>/dev/null | head -n 1)"
if [[ -z "$META_FRAG" ]]; then
  echo "没有 <meta name=\"dangerous-version\" ...>：前端版本哨兵会静默不工作" >&2
  exit 3
fi

META_V="$(printf '%s' "$META_FRAG" | sed -n 's/.*content="\([^"]*\)".*/\1/p')"
if [[ -z "$META_V" ]]; then
  echo "meta 存在但没有 content：${META_FRAG}" >&2
  exit 4
fi

printf '%s\n' "$META_V"

if [[ -n "$EXPECT" && "$META_V" != "$EXPECT" ]]; then
  echo "前端产物版本=${META_V} ≠ 期望=${EXPECT}" >&2
  exit 5
fi
exit 0
