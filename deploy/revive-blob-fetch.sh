#!/usr/bin/env bash
# 复活「已放弃回源」的图片（v0.57.0 / 迁移 0047）
#
# ══════════════════════════════════════════════════════════════════════════
# 一、为什么需要这个脚本
# ══════════════════════════════════════════════════════════════════════════
# v0.57.0 之前，一张取不到的图会被**永远重试**：20 张坏图按 created_at 占满
# 候选队头，排在后面的图一次都轮不到（生产上是 1307 条同类告警）。
# v0.57.0 之后判死两条路 —— 源端 404 当场放弃、连续不可达满 7 天放弃 ——
# 已放弃的行被 `ListBlobsMissingBytes` 的谓词排除，队头让开。
#
# 但「放弃」必须是**可撤销**的：源端把图删了又补回来、cpolar 隧道恢复、
# 两端 KEK 晚对齐、备份还原 —— 这些故障都会过去，而图仍在 30 天 TTL 里。
#
# 在此之前，`store.ReviveBlobFetches` 只有 e2e 用例在调，**没有任何人工入口**：
# 仓库里写着「入口是 psql 或运维脚本」，而那个脚本并不存在。运维现场只能手写
# SQL，而手写几乎一定会漏列（见下）。这个脚本补的就是那个洞。
#
# ══════════════════════════════════════════════════════════════════════════
# 二、🔴 复活必须四列一起清
# ══════════════════════════════════════════════════════════════════════════
#     fetch_gave_up_at / fetch_attempts / fetch_first_failed_at / fetch_last_error
#
# 只清 `fetch_gave_up_at` 的后果是**看起来像「复活没生效」**：下一轮失败时
# `fetch_first_failed_at` 还是八天前，判据当场满足「> 7 天」→ 立刻再判死。
# 而库里每一列都有值，没有任何一处报错。同一个形状在 0034 的 dead_at /
# done_at 上已经栽过一次：**半活状态比全死更难查**。
#
# 所以本脚本的 UPDATE 与 server/internal/store/media_meta.go 的
# `ReviveBlobFetches` 是同一组列，且有一条 Go 守卫
# （server/internal/store/revive_script_test.go）比对两者的 SET 列集合 ——
# 将来谁给 store 加了第五列而忘了改这里，测试会红。
#
# ══════════════════════════════════════════════════════════════════════════
# 三、用法
# ══════════════════════════════════════════════════════════════════════════
#   ./revive-blob-fetch.sh --stats
#       只看计数：总数 / 待补 / 已放弃 / 已过期。不改任何东西。
#
#   ./revive-blob-fetch.sh --list
#       列出全部已放弃的行（默认最多 20 条），带放弃原因与剩余 TTL。
#       等价于不带参数。**永不写库。**
#
#   ./revive-blob-fetch.sh <blob_id> [<blob_id> ...]
#       预览指定几行。仍是 dry-run。
#
#   ./revive-blob-fetch.sh <blob_id> --apply
#       真复活这几行。
#
#   ./revive-blob-fetch.sh --all --apply [--max 20]
#       复活最近的 N 条已放弃的。**N 默认 20 且必须显式给 --all**，
#       因为一次性把几百张坏图塞回队头 = 把 v0.57.0 修掉的那个事故装回去
#       （每轮 30 秒一批请求 + 一批日志）。分批来，看完日志再下一批。
#
#   --dsn <url>    指定 DSN；不给自己按 server.env 找（见下）
#   -h / --help    本说明
#
# 退出码：0 正常；1 参数错误 / 连不上库；2 有行被跳过（过期或已清理）。
#
# ══════════════════════════════════════════════════════════════════════════
# 四、DSN 从哪来（两端路径不同，所以按顺序找）
# ══════════════════════════════════════════════════════════════════════════
#   1. 环境变量 DANGEROUS_DB_DSN
#   2. /etc/dangerous/server.env            （n1 阿里云）
#   3. ~/.config/dangerous/server.env       （n0 树莓派，systemd --user）
#   4. ./server.env                         （临时目录里手动跑）
#
# 密码不会被打出来：脚本只打印脱敏后的 `user:***@host/db`。
#
# ══════════════════════════════════════════════════════════════════════════
# 五、🔴 哪些行会被跳过（以及为什么跳过是对的）
# ══════════════════════════════════════════════════════════════════════════
#   purged_at 非空   字节已被 TTL 清理任务删掉，元数据只是残留。
#                    复活它会让候选谓词重新捞到一行「没有字节、也没有出处」的记录，
#                    每天白跑一次请求。
#   expires_at 已过  源端 30 天 TTL 也到期了（两端 TTL 同源，几乎同时）。
#                    复活只是让这一行在下一轮被 `expires_at > now()` 再排除一次，
#                    除了日志噪音什么也不会发生。**判死窗口 7 天总是先于 TTL**，
#                    所以「能复活」和「还值得复活」是同一个小窗口 —— 过期就别救了。
#
# 脚本**不提供** --include-expired：真要那样做，说明该修的是 TTL 或备份，
# 而不是复活一条注定被清的行。需要的话手写 SQL，别把这个开关留在这里被误用。
set -uo pipefail

SELF="$(basename "$0")"
MAX=20
APPLY=0
MODE="list"        # list | stats
ALL=0
IDS=""
DSN="${DANGEROUS_DB_DSN:-}"

die()  { printf '🔴 %s\n' "$1" >&2; exit "${2:-1}"; }
note() { printf '%s\n' "$1"; }

# 帮助文本就是文件开头那段注释，截到 set 之前。不用固定行号：改注释不会让它错位。
usage() { awk 'NR>1 && /^set -uo/ {exit} NR>1 {sub(/^# ?/, ""); print}' "$0"; exit 0; }

# ── 参数 ──────────────────────────────────────────────────────────────────
while [ $# -gt 0 ]; do
  case "$1" in
    -h|--help)   usage ;;
    --stats)     MODE="stats" ;;
    --list)      MODE="list" ;;
    --apply)     APPLY=1 ;;
    --all)       ALL=1 ;;
    --max)       shift; MAX="${1:-}"; [ -n "$MAX" ] || die "--max 需要一个数" ;;
    --max=*)     MAX="${1#*=}" ;;
    --dsn)       shift; DSN="${1:-}"; [ -n "$DSN" ] || die "--dsn 需要一个 DSN" ;;
    --dsn=*)     DSN="${1#*=}" ;;
    -*)          die "不认识的选项：$1（--help 看用法）" ;;
    *)
      # blob_id 只允许这套字符集。拼进 SQL 数组字面量之前必须先挡住引号，
      # 否则一个 `'` 就能把 WHERE 段整体改写。
      case "$1" in
        *[!A-Za-z0-9_-]*) die "blob_id 含非法字符：$1" ;;
      esac
      IDS="${IDS:+$IDS }$1"
      MODE="list"
      ;;
  esac
  shift
done

case "$MAX" in ''|*[!0-9]*) die "--max 必须是正整数" ;; esac
[ "$MAX" -ge 1 ] || die "--max 必须 ≥ 1"
[ "$MAX" -le 200 ] || die "--max 最多 200（再多就不是「复活」，是把队头重新堵上）"
if [ "$ALL" = "1" ] && [ -n "$IDS" ]; then
  die "--all 与显式 blob_id 不能同时给（一个说「全部」，一个说「就这几条」）"
fi

# ── 找 DSN ────────────────────────────────────────────────────────────────
if [ -z "$DSN" ]; then
  for f in /etc/dangerous/server.env \
           "$HOME/.config/dangerous/server.env" \
           "$HOME/dangerous/server.env" \
           ./server.env; do
    [ -r "$f" ] || continue
    v="$(grep -E '^DANGEROUS_DB_DSN=' "$f" 2>/dev/null | tail -1 | cut -d= -f2-)"
    if [ -n "$v" ]; then DSN="$v"; DSN_FROM="$f"; break; fi
  done
fi
[ -n "$DSN" ] || die "找不到 DSN：设 DANGEROUS_DB_DSN，或用 --dsn 指定（--help 第四节）"

command -v psql >/dev/null 2>&1 || die "没有 psql（n0 上是系统级安装，不在 ~/.local）"

mask() { printf '%s' "$1" | sed -E 's#(//[^:/@]+):[^@]*@#\1:***@#'; }

q() { psql "$DSN" -v ON_ERROR_STOP=1 -P pager=off "$@"; }

# 连不上就别继续 —— 后面每一条查询都会以同样的方式失败，报错会淹掉真正的原因。
if ! q -tAc 'SELECT 1' >/dev/null 2>&1; then
  die "连不上数据库：$(mask "$DSN")
   · n0：DSN 在 ~/.config/dangerous/server.env
   · n1：DSN 在 /etc/dangerous/server.env
   · 本机临时库：--dsn 'postgres://...'"
fi

WHO="$(q -tAc 'SELECT current_database() || '"'"' @ '"'"' || current_user')"
note "=== 复活已放弃回源的图片 ==="
note "库：$WHO"
[ -n "${DSN_FROM:-}" ] && note "DSN 来自：$DSN_FROM"
note "DSN：$(mask "$DSN")"
note ""

# ── --stats ───────────────────────────────────────────────────────────────
if [ "$MODE" = "stats" ]; then
  q -tA -F '  ' -c "
    SELECT
      '总数      ' || count(*),
      '待补      ' || count(*) FILTER (WHERE storage_path = '' AND origin_node IS NOT NULL
                                         AND purged_at IS NULL AND expires_at > now()),
      '已放弃    ' || count(*) FILTER (WHERE fetch_gave_up_at IS NOT NULL),
      '可复活    ' || count(*) FILTER (WHERE fetch_gave_up_at IS NOT NULL
                                         AND purged_at IS NULL AND expires_at > now()),
      '过期/已清 ' || count(*) FILTER (WHERE fetch_gave_up_at IS NOT NULL
                                         AND (purged_at IS NOT NULL OR expires_at <= now()))
      FROM image_blobs"
  exit 0
fi

# ── 预览 ──────────────────────────────────────────────────────────────────
WHERE_IDS=""
if [ -n "$IDS" ]; then
  LIST="$(printf "'%s'," $IDS)"
  WHERE_IDS="AND blob_id = ANY (ARRAY[${LIST%,}])"
fi

# state 三态的含义见脚本第四节。have_bytes 与 revivable 都会复活 ——
# 前者是「字节已经有了、只是记账没清」，清掉记账是无害的修正。
SQL_PREVIEW="
  SELECT blob_id,
         origin_node AS node,
         fetch_attempts AS tries,
         to_char(fetch_gave_up_at AT TIME ZONE 'Asia/Shanghai', 'MM-DD HH24:MI') AS gave_up,
         CASE
           WHEN purged_at IS NOT NULL THEN 'purged'
           WHEN expires_at <= now()   THEN 'expired'
           WHEN storage_path <> ''    THEN 'have_bytes'
           ELSE 'revivable'
         END AS state,
         round(EXTRACT(EPOCH FROM (expires_at - now())) / 86400.0, 1) AS ttl_days,
         -- 🔴 换行必须在这里替换掉。fetch_last_error 里存的是 Go 的 error 串，
         -- 多行是常态（「回源失败: ... / 原因: ...」）。psql -tA 会把这些换行
         -- 原样吐出来，下游按行读的 awk 就会把一条记录拆成两行：第二行的
         -- 第五列是错的，state 判据跟着错，于是「跳过过期行」在表格里看不出来。
         -- （这段 SQL 整体包在双引号里，注释里**不能**出现美元加数字的列引用，
         --   shell 会先按变量展开、set -u 直接报 unbound。写成「第五列」。）
         left(replace(replace(coalesce(fetch_last_error, ''), E'\\n', ' '), E'\\r', ' '), 80) AS last_error
    FROM image_blobs
   WHERE fetch_gave_up_at IS NOT NULL
     $WHERE_IDS
   ORDER BY fetch_gave_up_at
   LIMIT $MAX"

ROWS="$(q -tA -F '|' -c "$SQL_PREVIEW")" || die "查询失败"

if [ -z "$ROWS" ]; then
  note "没有已放弃的行。"
  if [ -n "$IDS" ]; then
    note ""
    note "注意：你指定的 blob_id 不在「已放弃」状态里 —— 可能从来没判死、或者已经复活过、"
    note "      或者已经被 TTL 清理（那一行不存在了）。用 --list 看现在有哪些。"
  fi
  exit 0
fi

note "已放弃的行（最多 $MAX 条，按放弃时间升序）："
note ""
printf '%s\n' "$ROWS" | awk -F'|' '
  BEGIN {
    printf "%-28s %-4s %-5s %-11s %-11s %-8s %s\n",
           "blob_id", "node", "tries", "gave_up", "state", "ttl_days", "last_error"
    printf "%-28s %-4s %-5s %-11s %-11s %-8s %s\n",
           "----------------------------", "----", "-----", "-----------",
           "-----------", "--------", "----------"
  }
  { printf "%-28s %-4s %-5s %-11s %-11s %-8s %s\n", $1, $2, $3, $4, $5, $6, $7 }
'
note ""

# 取列用 cut + grep，**不用 awk**。原因：这几行都写成 "$(...)"，而 awk 的
# 字段引用是 `$5` —— 在双引号里 shell 会先把 `$5` 当位置参数展开，set -u 下
# 直接 unbound（这个脚本第一次跑就是这么挂的）。awk 要写就得放在单引号外层，
# 那又和后续的变量拼接打架。cut -f5 没有这个歧义。
REVIVABLE="$(printf '%s\n' "$ROWS" | cut -d'|' -f5 | grep -cE '^(revivable|have_bytes)$' || true)"
SKIPPED="$(printf '%s\n' "$ROWS"   | cut -d'|' -f5 | grep -cE '^(expired|purged)$'      || true)"
TOTAL_GAVEUP="$(q -tAc 'SELECT count(*) FROM image_blobs WHERE fetch_gave_up_at IS NOT NULL')"

note "计划：复活 $REVIVABLE 条，跳过 $SKIPPED 条（过期或已被清理，复活没有意义）"
if [ "$ALL" = "1" ] && [ "$TOTAL_GAVEUP" -gt "$REVIVABLE" ]; then
  note "      库里共 $TOTAL_GAVEUP 条已放弃，本次只看最早放弃的 $MAX 条 —— 剩下的分批来。"
fi

if [ "$APPLY" != "1" ]; then
  note ""
  note "**这是预览，没有写库。** 确认无误后加 --apply 重跑同一条命令。"
  [ "$SKIPPED" -gt 0 ] && exit 2
  exit 0
fi

if [ "$REVIVABLE" = "0" ]; then
  die "这批里没有可复活的行（全部过期或已被清理）—— 没有任何东西被改动" 2
fi

# ── 落库 ──────────────────────────────────────────────────────────────────
# 只复活**预览里出现过的那批 blob_id**，不重新按条件扫。
# 重新扫会让「预览」与「落库」之间新判死的行被顺手复活（或者相反），
# 而运维以为自己批的是刚才看到的那一批。
# 再过一遍 purged/expires 是幂等保护，不是第二套判据 —— 判据只有一处，
# 就是上面那个 state 表达式；这里只是防「预览到落库之间的几秒里刚好被清理」。
PICK="$(printf '%s\n' "$ROWS" \
  | grep -E '\|(revivable|have_bytes)\|' \
  | cut -d'|' -f1 \
  | sed "s/.*/'&'/" \
  | paste -sd, -)"
# 上面用 `|state|` 做子串匹配，**不能用 `$` 锚**：state 是第五列，后面还有
# ttl_days 与 last_error 两列，行尾永远不是 state（第一次写就栽在这上面，
# PICK 于是变成空串 → `ARRAY[]` → PG 报「cannot determine type of empty array」，
# 而报错点在 SQL 里，看起来像 SQL 写错了）。子串匹配最多误配同一行的 error 文本，
# 而 cut -f1 取的仍是那一行的 blob_id，无害。
[ -n "$PICK" ] || die "内部错误：算出的待复活集合为空（预览说有 $REVIVABLE 条）" 1

# -q 是必须的：`psql -tAc "UPDATE ... RETURNING ..."` 在数据行之前还会打印
# 命令标签 `UPDATE 2`，而 -tA 只去掉表头和分隔符、不去它。少了这个 -q，
# 返回会被读成 3 行（两条 id + 一行标签），「已复活：3 条」就是假的，
# 而且还会把 `UPDATE 2` 当成一个 blob_id 打印出来。
APPLIED_IDS="$(q -tAq -c "
  WITH picked AS (
    SELECT blob_id FROM image_blobs
     WHERE fetch_gave_up_at IS NOT NULL
       AND purged_at IS NULL
       AND expires_at > now()
       AND blob_id = ANY (ARRAY[$PICK])
  )
  UPDATE image_blobs b
     SET fetch_gave_up_at = NULL,
         fetch_attempts = 0,
         fetch_first_failed_at = NULL,
         fetch_last_error = NULL
    FROM picked p
   WHERE b.blob_id = p.blob_id
  RETURNING b.blob_id")" || die "复活失败（单条语句，失败即回滚，什么都没改）"

AFFECTED="$(printf '%s\n' "$APPLIED_IDS" | grep -c . || true)"
[ -n "$APPLIED_IDS" ] || AFFECTED=0

note ""
note "已复活：$AFFECTED 条（四个字段一起清）"
printf '%s\n' "$APPLIED_IDS" | head -10 | sed 's/^/  · /'
if [ "$AFFECTED" -gt 10 ]; then note "  … 共 $AFFECTED 条"; fi
if [ "$AFFECTED" != "$REVIVABLE" ]; then
  note ""
  note "⚠️ 预览说 $REVIVABLE 条可复活，实际只更新了 $AFFECTED 条。"
  note "   通常是预览与落库之间那几秒里，有行刚好被 TTL 清理任务删掉（purged_at 落上）。"
  note "   不是故障，但值得看一眼：--stats 再看一次计数对不对。"
fi

note ""
note "接下来会发生什么（别急着判断成功与否）："
note "  · 下一轮复制循环（interval=30s）会把它们重新当候选，按 created_at 排序先补最老的；"
note "  · 源端这次能取到 → 字节落盘、stored_sha256 写回，记账列保持空；"
note "  · 源端仍回 404 → **当场再判死**。这是预期行为（终态不重试），不是失败；"
note "    这时别再复活，去查源端那一行是不是真的没了（重新上传一张，或接受缺失）。"
note ""
note "怎么确认："
note "  n0：tail -n 100 ~/.local/share/dangerous/logs/server.log | grep -E '回源|放弃|补齐'"
note "  n1：journalctl -u dangerous --since '-5min' | grep -E '回源|放弃|补齐'"
note "  再看一眼：$SELF --stats"

[ "$SKIPPED" -gt 0 ] && exit 2
exit 0
