#!/usr/bin/env bash
# 把某个机器人的主模型槽切到「CodeBuddy CLI 大脑」（v0.59.0 / 迁移 0048）。
#
# ══════════════════════════════════════════════════════════════════════════
# 用前必读
# ══════════════════════════════════════════════════════════════════════════
# 前置条件（脚本不替你做，因为 API Key 只能本人取）：
#   1. 机器人 home_node 所在节点（当前 <BOT_ACCOUNT>=472 在 n0 树莓派）已装 CodeBuddy CLI；
#   2. 该节点已用 API Key 登录（CODEBUDDY_API_KEY + CODEBUDDY_INTERNET_ENVIRONMENT=internal）；
#   3. 服务已升级到 >= v0.59.0（含 codebuddy_cli 协议族 + 迁移 0048）。
#
# 🔴 CLI 是「本机 fork 进程」的大脑，不是 HTTP 上游：机器人跑在哪个节点，
#    CLI 就必须装并登录在哪个节点。跨节点调不到 —— 这是 Provider 的形态决定的。
#
# 默认 dry-run，只打印将要执行的 SQL；加 --apply 才真正改库。
# 只动 bot_model_slots 的一行（protocol/base_url/model），不碰 API Key、不改 primary_slot。
# 回滚：把 protocol/base_url/model 改回原值即可（脚本会打印原值）。
#
# 用法（在机器人所在节点的服务器上跑）：
#   bash deploy/use-codebuddy-brain.sh                      # dry-run，看计划
#   bash deploy/use-codebuddy-brain.sh --apply              # 真切换
#   bash deploy/use-codebuddy-brain.sh --bot 472 --slot 1 --bin /opt/codebuddy/bin/codebuddy --model sonnet --apply
#   bash deploy/use-codebuddy-brain.sh --rollback --apply   # 从备份表恢复原配置
set -euo pipefail

BOT_ID=472
SLOT=1
CLI_BIN=""      # 留空 = PATH 里的 codebuddy
MODEL=""        # 留空 = CLI 默认模型
APPLY=0
ROLLBACK=0
DSN="${DANGEROUS_DB_DSN:-}"
ENV_FILE="${DANGEROUS_ENV_FILE:-/etc/dangerous/server.env}"

while [[ $# -gt 0 ]]; do
  case "$1" in
    --apply)    APPLY=1; shift ;;
    --bot)      BOT_ID="$2"; shift 2 ;;
    --slot)     SLOT="$2"; shift 2 ;;
    --bin)      CLI_BIN="$2"; shift 2 ;;
    --model)    MODEL="$2"; shift 2 ;;
    --dsn)      DSN="$2"; shift 2 ;;
    --env-file) ENV_FILE="$2"; shift 2 ;;
    --rollback) ROLLBACK=1; shift ;;
    -h|--help)  sed -n '2,30p' "$0"; exit 0 ;;
    *) echo "未知参数：$1" >&2; exit 1 ;;
  esac
done

# 取 DSN：命令行 > 环境变量 > env 文件
if [[ -z "$DSN" ]]; then
  if [[ -r "$ENV_FILE" ]]; then
    set -a; # shellcheck disable=SC1090
    source "$ENV_FILE"; set +a
    DSN="${DANGEROUS_DB_DSN:-}"
  fi
fi
if [[ -z "$DSN" ]]; then
  echo "❌ 取不到 DANGEROUS_DB_DSN：用 --dsn 传，或让它出现在 $ENV_FILE" >&2
  exit 1
fi
command -v psql >/dev/null || { echo "❌ 需要 psql" >&2; exit 1; }

psqlq() { psql "$DSN" -tAc "$1"; }

if [[ "$ROLLBACK" -eq 1 ]]; then
  BAK="bot_model_slots_cbcli_bak"
  if [[ "$(psqlq "select to_regclass('$BAK') is not null")" != "t" ]]; then
    echo "❌ 没有备份表 $BAK，无法回滚" >&2; exit 1
  fi
  SQL="BEGIN;
UPDATE bot_model_slots s SET protocol=b.protocol, base_url=b.base_url, model=b.model
FROM $BAK b WHERE s.bot_id=b.bot_id AND s.slot=b.slot AND b.bot_id=$BOT_ID AND b.slot=$SLOT;
COMMIT;"
  echo "=== 回滚 SQL（从 $BAK 恢复 bot=$BOT_ID slot=$SLOT）==="; echo "$SQL"
  if [[ "$APPLY" -eq 1 ]]; then psql "$DSN" -v ON_ERROR_STOP=1 -c "$SQL"; echo "✅ 已回滚"; else echo "(dry-run，未执行；加 --apply 生效)"; fi
  exit 0
fi

echo "=== 当前槽位配置（bot=$BOT_ID slot=$SLOT）==="
psql "$DSN" -c "select bot_id,slot,enabled,protocol,base_url,model,api_key_last4 from bot_model_slots where bot_id=$BOT_ID and slot=$SLOT"
ROW=$(psqlq "select protocol||'|'||base_url||'|'||model from bot_model_slots where bot_id=$BOT_ID and slot=$SLOT")
if [[ -z "$ROW" ]]; then echo "❌ 槽位不存在" >&2; exit 1; fi
IFS='|' read -r OLD_PROTO OLD_BASE OLD_MODEL <<< "$ROW"
echo "原值：protocol=$OLD_PROTO base_url=$OLD_BASE model=$OLD_MODEL"

NEW_BASE="$CLI_BIN"
# 注意：base_url 有 NOT NULL 约束，留空不能用 NULL；用占位串表示「走 PATH」。
[[ -z "$NEW_BASE" ]] && NEW_BASE="PATH:codebuddy"
NEW_MODEL="$MODEL"
[[ -z "$NEW_MODEL" ]] && NEW_MODEL="(cli-default)"

# Provider 读 BaseURL 时，PATH:codebuddy 这个前缀要还原成空串 —— 见下方说明。
# 为避免引入特殊语义，默认直接写可执行文件全路径更稳；这里若用户没给 --bin，
# 就写 "codebuddy"（exec.Command 会去 PATH 找，效果等同留空）。
[[ "$NEW_BASE" == "PATH:codebuddy" ]] && NEW_BASE="codebuddy"
[[ "$NEW_MODEL" == "(cli-default)" ]] && NEW_MODEL=""

SQL="BEGIN;
-- 备份原值，供 --rollback 精确恢复（幂等：只在首建时写入当前值）
CREATE TABLE IF NOT EXISTS bot_model_slots_cbcli_bak (
  bot_id BIGINT NOT NULL, slot SMALLINT NOT NULL,
  protocol TEXT NOT NULL, base_url TEXT NOT NULL, model TEXT NOT NULL,
  backed_up_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  PRIMARY KEY (bot_id, slot)
);
INSERT INTO bot_model_slots_cbcli_bak (bot_id,slot,protocol,base_url,model)
VALUES ($BOT_ID,$SLOT,'$OLD_PROTO','$OLD_BASE','$OLD_MODEL')
ON CONFLICT (bot_id,slot) DO NOTHING;

UPDATE bot_model_slots
SET protocol='codebuddy_cli', base_url='$NEW_BASE', model='$NEW_MODEL'
WHERE bot_id=$BOT_ID AND slot=$SLOT;
COMMIT;"

echo "=== 切换 SQL ==="; echo "$SQL"
if [[ "$APPLY" -eq 1 ]]; then
  psql "$DSN" -v ON_ERROR_STOP=1 -c "$SQL"
  echo "✅ 已切换。核对："
  psql "$DSN" -c "select bot_id,slot,protocol,base_url,model from bot_model_slots where bot_id=$BOT_ID and slot=$SLOT"
  echo "提示：切换只改 DB，无需重启服务（槽位每次调用实时读库）。"
  echo "回滚：bash $0 --rollback --apply"
else
  echo "(dry-run，未执行；加 --apply 生效)"
fi
