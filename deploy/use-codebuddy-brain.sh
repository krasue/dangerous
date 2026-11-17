#!/usr/bin/env bash
# 把某个机器人的主模型槽切到「CodeBuddy 大脑」（v0.60.0 / 迁移 0048）。
#
# ══════════════════════════════════════════════════════════════════════════
# 两种大脑形态（v0.60.0 起）
# ══════════════════════════════════════════════════════════════════════════
#  A) 远程桥接（推荐，当前 <N2_MACHINE> 方案）：--url https://host/api/brain --token <令牌>
#     CLI 装在第三台机器，IM 节点通过 HTTPS 调桥接口。桥接口强制 --tools ""。
#  B) 本机 CLI：--bin /opt/codebuddy/bin/codebuddy
#     CLI 装在机器人所在节点本机（v0.59.0 行为，保留兼容）。
#
# 前置条件：
#   1. 服务已升级到 >= v0.60.0（含桥接模式 + 新输出解析 + 迁移 0048）。
#   2. 桥接口已部署且 token 有效（远程模式）；或本机 CLI 已装已登录（本机模式）。
#   3. 环境变量或 --env-file 提供 DANGEROUS_ADMIN_USERNAME / DANGEROUS_ADMIN_PASSWORD。
#      —— 用管理 API 写入，api_key（桥接令牌）由服务端用 KEK 加密存储，脚本不碰明文落库。
#
# 🔴 CLI/桥接大脑形态与「真人消息」无关：只换机器人回答用的大脑，收发/人设/联邦全保留。
#
# 默认 dry-run，只打印将要调用的 API；加 --apply 才真正执行。
# 切换前用 psql 把原槽位配置存进备份表 bot_model_slots_cbcli_bak（--rollback 精确恢复）。
#
# 用法：
#   # 远程桥接（<N2_MACHINE>）
#   bash deploy/use-codebuddy-brain.sh --url https://<N2_PUBLIC_HOST>/api/brain \
#        --token '<令牌>' --model hy4flash --apply
#   # 本机 CLI
#   bash deploy/use-codebuddy-brain.sh --bin /opt/codebuddy/bin/codebuddy --model sonnet --apply
#   # 回滚
#   bash deploy/use-codebuddy-brain.sh --rollback --apply
set -euo pipefail

BOT_ID=472
SLOT=1
CLI_BIN=""
BRIDGE_URL=""
BRIDGE_TOKEN=""
MODEL=""
APPLY=0
ROLLBACK=0
BASE="${DANGEROUS_BASE_URL:-http://127.0.0.1:8080}"
DSN="${DANGEROUS_DB_DSN:-}"
ENV_FILE="${DANGEROUS_ENV_FILE:-/etc/dangerous/server.env}"
ADMIN_USER=""
ADMIN_PASS=""

while [[ $# -gt 0 ]]; do
  case "$1" in
    --apply)     APPLY=1; shift ;;
    --bot)       BOT_ID="$2"; shift 2 ;;
    --slot)      SLOT="$2"; shift 2 ;;
    --bin)       CLI_BIN="$2"; shift 2 ;;
    --url)       BRIDGE_URL="$2"; shift 2 ;;
    --token)     BRIDGE_TOKEN="$2"; shift 2 ;;
    --model)     MODEL="$2"; shift 2 ;;
    --base)      BASE="$2"; shift 2 ;;
    --dsn)       DSN="$2"; shift 2 ;;
    --env-file)  ENV_FILE="$2"; shift 2 ;;
    --rollback)  ROLLBACK=1; shift ;;
    -h|--help)   sed -n '2,34p' "$0"; exit 0 ;;
    *) echo "未知参数：$1" >&2; exit 1 ;;
  esac
done

# 取 DSN / admin 凭证：命令行 > 环境变量 > env 文件
if [[ -r "$ENV_FILE" ]]; then
  set -a; # shellcheck disable=SC1090
  source "$ENV_FILE"; set +a
fi
DSN="${DSN:-${DANGEROUS_DB_DSN:-}}"
ADMIN_USER="${ADMIN_USER:-${DANGEROUS_ADMIN_USERNAME:-}}"
ADMIN_PASS="${ADMIN_PASS:-${DANGEROUS_ADMIN_PASSWORD:-}}"
command -v psql >/dev/null || { echo "❌ 需要 psql" >&2; exit 1; }

# ── 备份 / 回滚（psql 直连，与切换解耦）────────────────────────────
BAK="bot_model_slots_cbcli_bak"
psqlq() { psql "$DSN" -tAc "$1"; }

backup_current() {
  [[ -n "$DSN" ]] || { echo "⚠️ 无 DSN，跳过备份" >&2; return; }
  psql "$DSN" -v ON_ERROR_STOP=1 -c "
  CREATE TABLE IF NOT EXISTS $BAK (
    bot_id BIGINT NOT NULL, slot SMALLINT NOT NULL,
    protocol TEXT NOT NULL, base_url TEXT NOT NULL, model TEXT NOT NULL,
    backed_up_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (bot_id, slot)
  );
  INSERT INTO $BAK (bot_id,slot,protocol,base_url,model)
  SELECT bot_id,slot,protocol,base_url,model FROM bot_model_slots
  WHERE bot_id=$BOT_ID AND slot=$SLOT
  ON CONFLICT (bot_id,slot) DO NOTHING;" >/dev/null
}

if [[ "$ROLLBACK" -eq 1 ]]; then
  [[ -n "$DSN" ]] || { echo "❌ 回滚需要 --dsn 或 env 里的 DANGEROUS_DB_DSN" >&2; exit 1; }
  if [[ "$(psqlq "select to_regclass('$BAK') is not null")" != "t" ]]; then
    echo "❌ 没有备份表 $BAK，无法回滚" >&2; exit 1
  fi
  SQL="BEGIN;
  UPDATE bot_model_slots s SET protocol=b.protocol, base_url=b.base_url, model=b.model
  FROM $BAK b WHERE s.bot_id=b.bot_id AND s.slot=b.slot AND b.bot_id=$BOT_ID AND b.slot=$SLOT;
  COMMIT;"
  echo "=== 回滚 SQL（从 $BAK 恢复 bot=$BOT_ID slot=$SLOT）==="; echo "$SQL"
  echo "⚠️ 回滚只恢复 protocol/base_url/model；桥接令牌仍留在 api_key_cipher 里（无害，如需清除用管理端）。"
  if [[ "$APPLY" -eq 1 ]]; then psql "$DSN" -v ON_ERROR_STOP=1 -c "$SQL"; echo "✅ 已回滚"; else echo "(dry-run，未执行；加 --apply 生效)"; fi
  exit 0
fi

# 参数校验：二选一
if [[ -n "$BRIDGE_URL" && -n "$CLI_BIN" ]]; then echo "❌ --url 与 --bin 只能用一个" >&2; exit 1; fi
if [[ -z "$BRIDGE_URL" && -z "$CLI_BIN" ]]; then echo "❌ 必须给 --url（远程桥接）或 --bin（本机 CLI）之一" >&2; exit 1; fi
if [[ -n "$BRIDGE_URL" && "$BRIDGE_URL" != http://* && "$BRIDGE_URL" != https://* ]]; then
  echo "❌ --url 必须以 http:// 或 https:// 开头" >&2; exit 1
fi
if [[ -n "$BRIDGE_URL" && -z "$BRIDGE_TOKEN" ]]; then echo "⚠️ 远程桥接未给 --token：若桥接口需要鉴权会失败" >&2; fi
[[ -z "$ADMIN_USER" || -z "$ADMIN_PASS" ]] && { echo "❌ 缺 admin 凭证（DANGEROUS_ADMIN_USERNAME / DANGEROUS_ADMIN_PASSWORD）" >&2; exit 1; }

if [[ -n "$BRIDGE_URL" ]]; then NEW_BASE="$BRIDGE_URL"; else NEW_BASE="$CLI_BIN"; fi
NEW_MODEL="$MODEL"
[[ -z "$NEW_MODEL" ]] && NEW_MODEL="hy4flash"

echo "=== 当前槽位配置（bot=$BOT_ID slot=$SLOT）==="
if [[ -n "$DSN" ]]; then
  psql "$DSN" -c "select bot_id,slot,enabled,protocol,base_url,model,api_key_last4 from bot_model_slots where bot_id=$BOT_ID and slot=$SLOT" || true
fi

# 若没指定 model，尽量沿用原值
if [[ -z "$MODEL" && -n "$DSN" ]]; then
  OLD_MODEL=$(psqlq "select model from bot_model_slots where bot_id=$BOT_ID and slot=$SLOT" || true)
  [[ -n "$OLD_MODEL" ]] && NEW_MODEL="$OLD_MODEL"
fi

# 组装管理 API 的 PUT body。api_key 只有桥接模式才带（明文，服务端加密）。
BODY=$(python3 - "$NEW_BASE" "$NEW_MODEL" "$BRIDGE_TOKEN" <<'PY'
import json,sys
base, model, token = sys.argv[1], sys.argv[2], sys.argv[3]
obj = {
  "protocol": "codebuddy_cli",
  "base_url": base,
  "model": model,
  "provider_key": "codebuddy",
}
if token:
  obj["api_key"] = token
print(json.dumps(obj, ensure_ascii=False))
PY
)

echo "=== 将调用 PUT $BASE/api/v1/admin/bots/$BOT_ID/slots/$SLOT ==="
echo "=== body（token 脱敏）==="
echo "$BODY" | python3 -c "import json,sys;d=json.load(sys.stdin);d['api_key']='***' if d.get('api_key') else '(none)';print(json.dumps(d,ensure_ascii=False))"

if [[ "$APPLY" -eq 1 ]]; then
  echo "=== 登录取 admin token ==="
  LOGIN=$(curl -sS --max-time 15 -X POST "$BASE/api/v1/login" -H 'Content-Type: application/json' \
    -d "$(python3 -c "import json;print(json.dumps({'username':'$ADMIN_USER','password':'$ADMIN_PASS'}))")")
  TOKEN=$(echo "$LOGIN" | python3 -c "import json,sys;print(json.load(sys.stdin).get('token',''))" 2>/dev/null || true)
  [[ -z "$TOKEN" ]] && { echo "❌ 登录失败：$LOGIN" >&2; exit 1; }

  backup_current

  echo "=== 写入槽位 ==="
  RESP=$(curl -sS --max-time 20 -w '\n%{http_code}' -X PUT "$BASE/api/v1/admin/bots/$BOT_ID/slots/$SLOT" \
    -H 'Content-Type: application/json' -H "Authorization: Bearer $TOKEN" -d "$BODY")
  CODE=$(echo "$RESP" | tail -1)
  echo "HTTP $CODE"
  echo "$RESP" | head -n -1 | python3 -c "import json,sys;d=json.load(sys.stdin);print(json.dumps(d,ensure_ascii=False,indent=2))" 2>/dev/null || echo "$RESP" | head -n -1
  [[ "$CODE" != "200" ]] && { echo "❌ 写入失败" >&2; exit 1; }

  echo "=== 测试连接（真实调一次桥接口）==="
  curl -sS --max-time 120 -X POST "$BASE/api/v1/admin/bots/$BOT_ID/slots/$SLOT/test" \
    -H 'Content-Type: application/json' -H "Authorization: Bearer $TOKEN" -d '{}' | \
    python3 -c "import json,sys;d=json.load(sys.stdin);print(json.dumps(d,ensure_ascii=False,indent=2))" 2>/dev/null || true

  echo "✅ 已切换。核对："
  [[ -n "$DSN" ]] && psql "$DSN" -c "select bot_id,slot,protocol,base_url,model,api_key_last4 from bot_model_slots where bot_id=$BOT_ID and slot=$SLOT"
  echo "提示：切换只改 DB，无需重启服务（槽位每次调用实时读库）。"
  echo "回滚：bash $0 --rollback --apply"
else
  echo "(dry-run，未执行；加 --apply 生效)"
fi
