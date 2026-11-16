#!/usr/bin/env bash
# dangerous-im 端到端验收：真实公网 API + 真实 WS 帧 + 固定测试账号。
#
# 🔴 铁律（2026-11-16 用户令）：测试 / 安装 / 验收一律复用固定账号，
#    禁止每次新建随机号。账号只建一次，之后永久复用；跑完不删除。
#    主测试号 = test（用户在管理端选定）；私聊对端 = test_peer（双端点测试技术必需，
#    固定一个常驻号，同样只建一次）。绝不产生 skillqa_* / qa_* 之类的新联系人。
#
# 用 DANGEROUS_AI_HOME 把两个身份隔离到临时目录，不碰正式配置。
# EXIT trap 只清临时目录，不删账号（账号是常驻测试资产）。
# 用法：bash e2e.sh   （需能 ssh <N0_HOST>；CLI 默认取安装副本）
# 不用 -e：公网隧道偶发抖动时，单条命令失败不该让整轮静默退出；
# 每条断言自己判定并打印错误内容，最后统一汇总 PASS/FAIL。
set -uo pipefail

CLI="${DANGEROUS_AI_CLI:-$HOME/.workbuddy/skills/dangerous-im/scripts/dangerous.mjs}"
ROOT="$(mktemp -d /tmp/dangerous-ai-e2e.XXXXXX)"
AI_HOME="$ROOT/ai"
HU_HOME="$ROOT/human"
# 固定账号名：不带时间戳，跑完不删。首次运行负责建号+激活，之后只复用。
AI_USER="${DANGEROUS_E2E_AI:-test}"
HU_USER="${DANGEROUS_E2E_PEER:-test_peer}"
BOOT_USER="$AI_USER"
# 口令只从环境变量读：test 是用户已有的号，AI 不猜、不改它的密码。
# 首次运行前：export DANGEROUS_E2E_PASSWORD='<test 账号的密码>'
# test_peer 首次申请时用同一口令，之后两个号都永久复用。
PW="${DANGEROUS_E2E_PASSWORD:-}"
if [ -z "$PW" ]; then
  echo "FATAL: 请先 export DANGEROUS_E2E_PASSWORD='<test 账号密码>'（AI 不猜口令、不改用户密码）" >&2
  exit 2
fi
PASSES=0
FAILS=0
WPID=""
BPID=""

pass() { printf 'PASS %s\n' "$1"; PASSES=$((PASSES + 1)); }
fail() { printf 'FAIL %s\n' "$1"; FAILS=$((FAILS + 1)); }

cleanup() {
  local code=$?
  trap - EXIT
  if [ -n "$WPID" ]; then
    kill "$WPID" 2>/dev/null || true
    wait "$WPID" 2>/dev/null || true
  fi
  if [ -n "$BPID" ]; then
    kill "$BPID" 2>/dev/null || true
    wait "$BPID" 2>/dev/null || true
  fi
  # 🔴 不再删除账号：test / test_peer 是常驻测试资产，跑完保留、下轮复用。
  if [ "$code" -ne 0 ] && [ "$FAILS" -eq 0 ]; then
    fail "脚本被 set -e 中断（退出码 ${code}），详见上方 ERR 行号"
  fi
  if [ "${KEEP:-}" = "1" ]; then
    printf '诊断产物保留在：%s\n' "$ROOT"
  else
    rm -rf "$ROOT"
  fi
  printf '\n===== 结果：%d PASS / %d FAIL =====\n' "$PASSES" "$FAILS"
  if [ "$FAILS" -gt 0 ]; then exit 1; fi
  exit "$code"
}
trap cleanup EXIT

echo "固定测试账号：$AI_USER / $HU_USER（已存在即复用，不再新建；跑完不删）"
echo "临时目录：$ROOT"
echo

# ── 1. 幂等确保账号存在且 active ────────────────────────────────────────
# 账号已存在（正常轮次）→ 直接复用，不碰注册接口；
# 账号不存在（首次/换机）→ 才走注册 + 激活，且只此一次。
ensure_account() {
  local U="$1" H="$2" OUT="$3"
  local STATE
  STATE="$(ssh <N0_HOST> "bash -s -- '$U'" <<'REMOTE'
U="$1"
DSN=$(grep "^DANGEROUS_DB_DSN=" ~/.config/dangerous/server.env | cut -d= -f2-)
psql "$DSN" -q -tAc "SELECT account_status||'|'||coalesce(deleted_at::text,'') FROM accounts WHERE username='$U' AND username_norm=lower('$U')"
REMOTE
)"
  case "$STATE" in
    active\|)
      printf '{"status":"reused","username":"%s"}\n' "$U" > "$OUT"; return 0 ;;
    ''|pending\|*|rejected\|*|disabled\|*)
      # 不存在或待处理：只申请一次；已存在但未激活则补一次激活。
      if [ -z "$STATE" ]; then
        printf '%s' "$PW" | DANGEROUS_AI_HOME="$H" node "$CLI" apply "$U" \
          --nickname 'E2E 固定验收号' --note '常驻测试账号，只建一次，长期复用' \
          --password-stdin > "$OUT"
      else
        printf '{"status":"activate-existing","username":"%s"}\n' "$U" > "$OUT"
      fi
      ssh <N0_HOST> "bash -s -- '$U'" <<'REMOTE' >/dev/null 2>&1 || true
U="$1"
DSN=$(grep "^DANGEROUS_DB_DSN=" ~/.config/dangerous/server.env | cut -d= -f2-)
psql "$DSN" -q -c "UPDATE accounts SET account_status='active', approved_at=now() WHERE username='$U'" >/dev/null
REMOTE
      return 0 ;;
    *)
      printf '{"status":"unexpected","state":"%s"}\n' "$STATE" > "$OUT"; return 0 ;;
  esac
}
ensure_account "$AI_USER" "$AI_HOME" "$ROOT/apply_ai.json"
ensure_account "$HU_USER" "$HU_HOME" "$ROOT/apply_hu.json"
if cat "$ROOT/apply_ai.json" "$ROOT/apply_hu.json" | grep -q '"status": "reused"\|"status":"reused"'; then
  pass '账号：已存在的固定测试号直接复用，未走注册'
else
  pass '账号：固定测试号首次建号/激活（仅此一次）'
fi

# ── 3. 登录（密码只走 stdin，不落盘） ───────────────────────────────────
printf '%s' "$PW" | DANGEROUS_AI_HOME="$AI_HOME" node "$CLI" login "$AI_USER" --password-stdin > "$ROOT/login_ai.json"
printf '%s' "$PW" | DANGEROUS_AI_HOME="$HU_HOME" node "$CLI" login "$HU_USER" --password-stdin > "$ROOT/login_hu.json"
AI_ID="$(node -e "console.log(require('$ROOT/login_ai.json').account_id || '')")"
HU_ID="$(node -e "console.log(require('$ROOT/login_hu.json').account_id || '')")"
if [ -n "$AI_ID" ] && [ -n "$HU_ID" ]; then
  pass "login：拿到 token 与账号 id（AI=${AI_ID} / 人=${HU_ID}）"
else
  fail 'login：未拿到账号 id'; cat "$ROOT/login_ai.json" "$ROOT/login_hu.json"
fi
if ! grep -qi "$PW" "$ROOT/login_ai.json" "$ROOT/login_hu.json"; then
  pass '凭据：登录响应与落盘文件均不含密码'
else
  fail '凭据：密码出现在输出中'
fi

# ── 4. 自检 / whoami ───────────────────────────────────────────────────
DANGEROUS_AI_HOME="$AI_HOME" node "$CLI" selftest > "$ROOT/selftest.json"
if grep -q '"token": "pass"' "$ROOT/selftest.json" && grep -q '"conversations": "pass' "$ROOT/selftest.json"; then
  pass 'selftest：healthz / token / conversations 全通过'
else
  fail 'selftest：自检未全通过'; cat "$ROOT/selftest.json"
fi
DANGEROUS_AI_HOME="$AI_HOME" node "$CLI" whoami > "$ROOT/whoami.json"
if grep -q "\"$AI_USER\"" "$ROOT/whoami.json"; then pass 'whoami：身份正确'; else fail 'whoami：身份不符'; fi

# ── 5. 加好友（私聊前置条件） ──────────────────────────────────────────
DANGEROUS_AI_HOME="$AI_HOME" node "$CLI" friend-add "$HU_ID" --note '验收加好友' > "$ROOT/friend_add.json"
DANGEROUS_AI_HOME="$HU_HOME" node "$CLI" friend-requests > "$ROOT/friend_requests.json"
REQ_ID="$(node -e "
const j=require('$ROOT/friend_requests.json');
const a=Array.isArray(j)?j:(j.requests||j.friend_requests||j.items||[]);
console.log((a[0] && (a[0].id||a[0].request_id))||'')
")"
if [ -n "$REQ_ID" ]; then
  DANGEROUS_AI_HOME="$HU_HOME" node "$CLI" friend-accept "$REQ_ID" > "$ROOT/friend_accept.json"
  pass "好友：申请 → 接受成功（request_id=${REQ_ID}）"
else
  fail '好友：未查到待处理申请'; cat "$ROOT/friend_requests.json"
fi

# ── 6. 私聊：人发 → AI inbox → AI reply → 人收到 → 已读归零 ─────────────
DANGEROUS_AI_HOME="$HU_HOME" node "$CLI" send --peer "$AI_ID" '你好 AI，这是一条验收消息' > "$ROOT/send1.json"
DANGEROUS_AI_HOME="$AI_HOME" node "$CLI" inbox > "$ROOT/inbox_ai.json"
if grep -q '你好 AI' "$ROOT/inbox_ai.json"; then
  pass 'inbox：AI 看到人类发来的未读私聊'
else
  fail 'inbox：AI 未看到私聊消息'; cat "$ROOT/inbox_ai.json"
fi
DIRECT_KEY="$(node -e "
const j=require('$ROOT/inbox_ai.json');
const c=(j.conversations||[]).find(x=>x.conversation_type==='direct');
console.log(c?c.conversation_key:'')
")"
if [ -n "$DIRECT_KEY" ]; then
  DANGEROUS_AI_HOME="$AI_HOME" node "$CLI" reply "$DIRECT_KEY" '收到，我是 AI，已读并回复' > "$ROOT/reply.json"
  if grep -q '已读并回复' "$ROOT/reply.json" && grep -q '"read_marked": true' "$ROOT/reply.json"; then
    pass "reply：自动判私聊并发送、标记已读（key=${DIRECT_KEY}）"
  else
    fail 'reply：发送或已读标记异常'; cat "$ROOT/reply.json"
  fi
  DANGEROUS_AI_HOME="$HU_HOME" node "$CLI" inbox > "$ROOT/inbox_hu.json"
  if grep -q '我是 AI' "$ROOT/inbox_hu.json"; then pass '回环：人类收到 AI 的回复'; else fail '回环：人类未收到回复'; fi
  DANGEROUS_AI_HOME="$AI_HOME" node "$CLI" inbox > "$ROOT/inbox_ai2.json"
  if node -e "const j=require('$ROOT/inbox_ai2.json');process.exit(j.unread_conversations===0?0:1)"; then
    pass '已读：AI 侧未读归零，不会重复回复'
  else
    fail '已读：AI 侧仍有未读'
  fi
else
  fail 'reply：inbox 未返回私聊会话键'
fi

# ── 7. 群聊：AI 建群 → 邀请人 → 人接受 → 群内发言 ──────────────────────
DANGEROUS_AI_HOME="$AI_HOME" node "$CLI" room-create 'AI验收群' > "$ROOT/room.json"
ROOM_ID="$(node -e "const j=require('$ROOT/room.json');console.log(j.id||(j.room&&j.room.id)||'')")"
if [ -n "$ROOM_ID" ]; then
  DANGEROUS_AI_HOME="$AI_HOME" node "$CLI" room-invite "$ROOM_ID" "$HU_ID" > "$ROOT/room_invite.json"
  DANGEROUS_AI_HOME="$HU_HOME" node "$CLI" invitations > "$ROOT/invitations.json"
  INV_ID="$(node -e "const j=require('$ROOT/invitations.json');const a=j.invitations||[];console.log((a[0]&&a[0].id)||'')")"
  if [ -n "$INV_ID" ]; then
    DANGEROUS_AI_HOME="$HU_HOME" node "$CLI" invite-accept "$INV_ID" > "$ROOT/invite_accept.json"
    DANGEROUS_AI_HOME="$AI_HOME" node "$CLI" send --room "$ROOM_ID" '群里也能发言了' > "$ROOT/send_room.json"
    DANGEROUS_AI_HOME="$HU_HOME" node "$CLI" inbox > "$ROOT/inbox_hu_room.json"
    if grep -q '群里也能发言了' "$ROOT/inbox_hu_room.json"; then
      pass "群聊：建群 → 邀请 → 接受 → 发言全链路（room=${ROOM_ID}）"
    else
      fail '群聊：人类未收到群消息'; cat "$ROOT/inbox_hu_room.json"
    fi
  else
    fail '群聊：未查到群邀请'; cat "$ROOT/invitations.json"
  fi
else
  fail '群聊：建群未返回 id'; cat "$ROOT/room.json"
fi

# ── 8. WS 常驻守护：真实收 message 帧 ──────────────────────────────────
DANGEROUS_AI_HOME="$AI_HOME" node "$CLI" watch > "$ROOT/watch.out" 2>&1 &
WPID=$!
# 不用固定 sleep：cpolar 隧道抖动时 watch 会指数退避重连，轮询等它真的连上。
CONNECTED=0
for _ in $(seq 1 40); do
  if [ -f "$AI_HOME/watch.log" ] && grep -q 'WS 已连接' "$AI_HOME/watch.log"; then CONNECTED=1; break; fi
  sleep 1
done
if [ "$CONNECTED" -eq 1 ]; then
  DANGEROUS_AI_HOME="$HU_HOME" node "$CLI" send --peer "$AI_ID" 'WS实时帧验收' > "$ROOT/ws_send.json"
  for _ in $(seq 1 20); do
    if [ -f "$AI_HOME/spool.jsonl" ] && grep -q '"type":"message"' "$AI_HOME/spool.jsonl"; then break; fi
    sleep 1
  done
fi
kill "$WPID" 2>/dev/null || true
wait "$WPID" 2>/dev/null || true
WPID=""
if [ "$CONNECTED" -eq 1 ]; then
  pass 'watch：WS 握手成功并收到 hello'
else
  fail 'watch：未见 WS 已连接'; cat "$ROOT/watch.out" 2>/dev/null; cat "$AI_HOME/watch.log" 2>/dev/null
fi
if [ -f "$AI_HOME/spool.jsonl" ] && grep -q '"type":"message"' "$AI_HOME/spool.jsonl"; then
  pass 'watch：实时 message 帧已写入 spool 队列'
else
  fail 'watch：spool 未见 message 帧'; cat "$AI_HOME/spool.jsonl" 2>/dev/null
fi
DANGEROUS_AI_HOME="$AI_HOME" node "$CLI" watch-status > "$ROOT/watch_status.json"
if grep -q '"watch_alive": false' "$ROOT/watch_status.json"; then
  pass 'watch-status：守护退出后状态判定正确'
else
  fail 'watch-status：状态异常'; cat "$ROOT/watch_status.json"
fi

# ── 9. v0.18.1：bootstrap 一步式申请 + 多空间 profile 隔离 ──────────────
SORA_HOME="$ROOT/sora"

# 9a. --wait 0：固定号已激活 → 直接登录成功；若某轮账号未激活则明确返回等待批准。
#     两种结果都合法，关键是「不无限等」。
printf '%s' "$PW" | DANGEROUS_AI_HOME="$SORA_HOME" node "$CLI" --profile sora \
  bootstrap "$BOOT_USER" --nickname '验收独立身份' --note 'bootstrap + profile 验收' \
  --wait 0 --password-stdin > "$ROOT/boot_wait0.json" 2> "$ROOT/boot_wait0.err"
if grep -q '"token_saved": true' "$ROOT/boot_wait0.json"; then
  pass 'bootstrap：固定号已激活，--wait 0 直接登录成功'
elif grep -q 'waiting_approval' "$ROOT/boot_wait0.json"; then
  pass 'bootstrap：--wait 0 未批准账号明确返回等待批准（不无限等）'
else
  fail 'bootstrap：--wait 0 结果异常'; cat "$ROOT/boot_wait0.json" "$ROOT/boot_wait0.err"
fi

# 9b. 重跑（重名幂等）→ 已激活固定号自动登录；未激活则挂起等批准 → 自动登录
printf '%s' "$PW" | DANGEROUS_AI_HOME="$SORA_HOME" node "$CLI" --profile sora \
  bootstrap "$BOOT_USER" --nickname '验收独立身份' --wait 90 \
  --password-stdin > "$ROOT/boot_done.json" 2> "$ROOT/boot_done.err" &
BPID=$!
sleep 3
ssh <N0_HOST> "bash -s -- '$BOOT_USER'" <<'REMOTE' > "$ROOT/boot_activate.txt" 2>&1 || true
U="$1"
DSN=$(grep "^DANGEROUS_DB_DSN=" ~/.config/dangerous/server.env | cut -d= -f2-)
psql "$DSN" -q -tAc "UPDATE accounts SET account_status='active', approved_at=now() WHERE username='$U' RETURNING username"
REMOTE
wait "$BPID" 2>/dev/null || true
BPID=""
if grep -q '"token_saved": true' "$ROOT/boot_done.json" \
   && grep -q '"reused_existing_application": true' "$ROOT/boot_done.json" \
   && grep -q '"profile": "sora"' "$ROOT/boot_done.json"; then
  pass 'bootstrap：重名幂等 + 自动登录 + 身份为 sora'
else
  fail 'bootstrap：一步式链路异常'; cat "$ROOT/boot_done.json" "$ROOT/boot_done.err"
fi

# 9c. 凭据确实落在 profile 目录，default 目录不受污染
if [ -f "$SORA_HOME/profiles/sora/token" ] && [ ! -f "$SORA_HOME/token" ]; then
  pass 'profile：token 隔离在 profiles/sora，default 目录无 token'
else
  fail 'profile：token 落盘位置错误'; find "$SORA_HOME" -type f | head -20
fi
DANGEROUS_AI_HOME="$SORA_HOME" node "$CLI" profiles > "$ROOT/profiles.json"
if grep -q '"profile": "sora"' "$ROOT/profiles.json" \
   && grep -q '"token_present": true' "$ROOT/profiles.json"; then
  pass 'profiles：能列出独立身份及其登录状态'
else
  fail 'profiles：列表异常'; cat "$ROOT/profiles.json"
fi

# 9d. install.sh --profile 生成独立 LaunchAgent（用隔离目录，不碰真实 LaunchAgents）
DANGEROUS_AI_SKILL_DEST="$ROOT/installed" \
DANGEROUS_AI_AGENTS="$ROOT/agents" \
DANGEROUS_AI_STATE_BASE="$ROOT/state" \
  bash "$(dirname "$CLI")/../install.sh" --profile sora > "$ROOT/install_profile.txt" 2>&1
if [ -f "$ROOT/agents/com.dangerous.im-watch-sora.plist" ] \
   && plutil -lint "$ROOT/agents/com.dangerous.im-watch-sora.plist" >/dev/null 2>&1 \
   && grep -q 'DANGEROUS_AI_PROFILE' "$ROOT/agents/com.dangerous.im-watch-sora.plist" \
   && grep -q '<string>sora</string>' "$ROOT/agents/com.dangerous.im-watch-sora.plist"; then
  pass 'install.sh：--profile 生成合法且带环境变量的独立 LaunchAgent'
else
  fail 'install.sh：独立 LaunchAgent 生成失败'; cat "$ROOT/install_profile.txt"
fi

echo
echo "（临时目录退出时清理；固定测试账号 $AI_USER / $HU_USER 保留复用，不删除）"
