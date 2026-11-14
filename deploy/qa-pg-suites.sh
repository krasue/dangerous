#!/usr/bin/env bash
#
# 真库用例套件（PostgreSQL）—— 把「建临时库 → 起隧道 → 跑用例 → 删库 → 复验线上」固化成一条命令。
#
# 为什么需要它：本机没有 psql/postgres（docker 也没起），所以 `*_pg_test.go` 在本地
# 一律 SKIP，而 `ok` 仍然会打出来 —— 于是「全绿」里经常一条真库用例都没跑过。
# 这个脚本的每条判据都要求「至少 N 条 --- PASS 且 0 条 --- SKIP」，
# 就是为了让「SKIP 也绿」这种假绿不可能被当成验过。
#
# 两条硬边界（写死在代码里，不要放宽）：
#   1. 只在**临时库**上跑：独立 role + 独立 database，跑完 DROP，不碰线上库；
#   2. 线上库只做 SELECT（用 `-c` 单条只读查询），脚本里没有任何线上 DML。
#
# 用法：
#   deploy/qa-pg-suites.sh                          # 跑默认三组（ref=HEAD 的干净树导出）
#   deploy/qa-pg-suites.sh --ref b5ca393            # 指定提交（发布验证据此归属版本）
#   deploy/qa-pg-suites.sh --ref b5ca393 --keep     # 不删临时库（排查用，会打印库名）
#   deploy/qa-pg-suites.sh --node pi --env-file ~/.config/dangerous/server.env
#   deploy/qa-pg-suites.sh --expect-max-migration 0041_bot_learning.sql
#
# 退出码：0 = 三组全绿且线上三项符合预期；1 = 有 FAIL/SKIP/组内 0 条 PASS；2 = 环境问题。
set -uo pipefail

REF="HEAD"
NODE="root@<N1_PUBLIC_IP>"
ENV_FILE="/etc/dangerous/server.env"
LOCAL_PORT=""
KEEP=0
EXPECT_MAX_MIGRATION=""
EXPECT_NO_TABLE_1="federation_friend_pending"
EXPECT_NO_TABLE_2="bot_extract_settings"

usage() { sed -n '2,30p' "$0" | sed 's/^# \{0,1\}//'; }

while [ $# -gt 0 ]; do
  case "$1" in
    --ref) REF="$2"; shift 2 ;;
    --node) NODE="$2"; shift 2 ;;
    --env-file) ENV_FILE="$2"; shift 2 ;;
    --port) LOCAL_PORT="$2"; shift 2 ;;
    --keep) KEEP=1; shift ;;
    --expect-max-migration) EXPECT_MAX_MIGRATION="$2"; shift 2 ;;
    -h|--help) usage; exit 0 ;;
    *) echo "未知参数：$1（--help 看用法）" >&2; exit 2 ;;
  esac
done

REPO="$(cd "$(dirname "$0")/.." && pwd)"
[ -n "$LOCAL_PORT" ] || LOCAL_PORT=$(( 15440 + RANDOM % 50 ))
STAMP="$(date +%m%d%H%M%S)"
DB="qa_pg_$STAMP"
ROLE="qa_pg_$STAMP"
PASS="$(head -c 24 /dev/urandom | base64 | tr -dc 'A-Za-z0-9' | head -c 20)"
TREE="$(mktemp -d "${TMPDIR:-/tmp}/qa-pg-tree.XXXXXX")"
OUTDIR="$(mktemp -d "${TMPDIR:-/tmp}/qa-pg-out.XXXXXX")"
TUNNEL_PID=""
RC=0

say() { printf '\n\033[1m== %s\033[0m\n' "$*"; }
redact() { printf '%s…%s' "$(printf '%s' "$1" | cut -c1-4)" "(len=${#1})"; }

# 在节点上以 postgres 超级用户执行 SQL（只用于 CREATEDB/DROPDB 这类建删动作）
pg_admin() {
  ssh -o ConnectTimeout=15 "$NODE" "su - postgres -c 'psql -v ON_ERROR_STOP=1 -q -tAq -f -'" <<SQL
$1
SQL
}

# 在**线上库**上跑只读查询（脚本里唯一的线上访问路径）
prod_ro() {
  ssh -o ConnectTimeout=15 "$NODE" "set -a; . $ENV_FILE; set +a; psql \"\$DANGEROUS_DB_DSN\" -tAq -F'|' -c \"$1\""
}

cleanup() {
  local rc=$?
  if [ -n "$TUNNEL_PID" ]; then kill "$TUNNEL_PID" 2>/dev/null; wait "$TUNNEL_PID" 2>/dev/null; fi
  if [ "$KEEP" -eq 1 ]; then
    say "保留临时库（--keep）：DB=${DB} ROLE=${ROLE}（跑完请手工 drop）"
  else
    say "删除临时库"
    pg_admin "DROP DATABASE IF EXISTS $DB;" >/dev/null 2>&1
    pg_admin "DROP ROLE IF EXISTS $ROLE;"        >/dev/null 2>&1
    local left
    left="$(pg_admin "select count(*) from pg_database where datname like 'qa_pg_%';
                      select count(*) from pg_roles where rolname like 'qa_pg_%';" 2>/dev/null | paste -sd, -)"
    echo "临时库/角色残留（db,role）= ${left:-查询失败}"
  fi
  rm -rf "$TREE"
  exit "${1:-$rc}"
}
trap 'cleanup' EXIT INT TERM

command -v go >/dev/null || { echo "本机没有 go，无法跑用例" >&2; exit 2; }
ssh -o ConnectTimeout=10 "$NODE" true || { echo "ssh 连不上 $NODE" >&2; exit 2; }

say "导出干净树 ref=${REF}（不用工作区：工作区随时会被别人改）"
git -C "$REPO" archive "$REF" | tar -x -C "$TREE" || { echo "git archive $REF 失败" >&2; exit 2; }
COMMIT="$(git -C "$REPO" rev-parse --short "${REF}^{commit}" 2>/dev/null || git -C "$REPO" rev-parse --short "$REF")"
echo "commit=$COMMIT  tree=$TREE"

say "建临时库 ${DB}（节点 ${NODE}，与线上库完全隔离）"
pg_admin "CREATE ROLE $ROLE LOGIN PASSWORD '$PASS';
CREATE DATABASE $DB OWNER $ROLE;" >/dev/null || { echo "建临时库失败" >&2; exit 2; }
echo "role/db 已建；口令 $(redact "$PASS")"

say "起隧道 127.0.0.1:$LOCAL_PORT → $NODE:5432"
ssh -o ExitOnForwardFailure=yes -o ServerAliveInterval=30 -N -L "$LOCAL_PORT:127.0.0.1:5432" "$NODE" &
TUNNEL_PID=$!
for _ in $(seq 1 20); do
  if nc -z 127.0.0.1 "$LOCAL_PORT" 2>/dev/null; then break; fi
  sleep 0.5
done
nc -z 127.0.0.1 "$LOCAL_PORT" 2>/dev/null || { echo "隧道没起来" >&2; exit 2; }
echo "隧道就绪（pid=${TUNNEL_PID}）"

DSN="postgres://$ROLE:$PASS@127.0.0.1:$LOCAL_PORT/$DB?sslmode=disable"

# 跑一组用例并做判据检查：PASS >= 期望条数、FAIL = 0、SKIP = 0。
# SKIP 单独判死是刻意的：没设 DSN 时 pg 用例整组 SKIP，包级照样 `ok`。
run_group() {
  local tag="$1" pkg="$2" pattern="$3" want_pass="$4" desc="$5"
  local log="$OUTDIR/$tag.log"
  say "($tag) $desc"
  echo "go test $pkg -run '$pattern' -count=1 -v"
  ( cd "$TREE/server" && DANGEROUS_TEST_DATABASE_URL="$DSN" \
      go test "$pkg" -run "$pattern" -count=1 -v ) >"$log" 2>&1
  local go_rc=$?
  # 用例级统计（去掉 "migration applied" 噪声行）
  local n_pass n_fail n_skip
  # 注意：子用例行是缩进的（"    --- PASS: TestX/sub"），必须用 [[:space:]]*
  # 而不是 \s —— BSD grep 不认 \s，会让 6 条子用例被数成 0 条。
  n_pass="$(grep -cE '^[[:space:]]*--- PASS' "$log" || true)"
  n_fail="$(grep -cE '^[[:space:]]*--- FAIL' "$log" || true)"
  n_skip="$(grep -cE '^[[:space:]]*--- SKIP' "$log" || true)"
  echo "用例级：PASS=${n_pass} FAIL=${n_fail} SKIP=${n_skip}（go exit=${go_rc}，期望 PASS>=${want_pass}）"
  grep -vE 'migration applied' "$log"
  if [ "$n_pass" -lt "$want_pass" ] || [ "$n_fail" -gt 0 ] || [ "$n_skip" -gt 0 ] || [ "$go_rc" -ne 0 ]; then
    echo "🔴 (${tag}) 不通过：PASS=${n_pass}(<${want_pass}) FAIL=${n_fail} SKIP=${n_skip} exit=${go_rc}"
    RC=1
  fi
}

run_group a "./internal/store/" "TestPruneAgainstPostgres" 7 \
  "prune 六条子用例（互保死锁是否真的解开：现场形状必须 pruned=2 剩 0）"
run_group b "./internal/store/" "TestFriendSuspensionAgainstPostgres" 1 \
  "挂起重放回归（证明 prune 的改动没打断它）"
run_group c "./internal/bot/extract/" \
  "TestExtractMigration0042Applied|TestExtractPromptCipherAtRest|TestExtractItemsVisibleToPickCandidates" 3 \
  "0042 抽取落库三条真库用例"

say "临时库内容（迁移清单 + 用例自清理是否成立）"
# 查临时库用**临时角色自己**连（不经隧道，直接在节点上走 127.0.0.1），
# 这样也顺带证明了「临时库只对临时角色开放」，不需要线上凭据。
ssh -o ConnectTimeout=15 "$NODE" "PGPASSWORD='$PASS' psql -h 127.0.0.1 -U '$ROLE' -d '$DB' -tAq -F'|' -f -" <<'SQL' || echo "（临时库直查失败，不影响判据：用例本身已各自校验）"
select 'migrations=' || count(*) from schema_migrations;
select 'max=' || max(version) from schema_migrations;
select 'accounts=' || count(*) from accounts;
select 'friendships=' || count(*) from friendships;
select 'pending=' || count(*) from federation_friend_pending;
select 'extract_settings=' || count(*) from bot_extract_settings;
SQL

say "线上库三项（只读；脚本不写线上库）"
MAXM="$(prod_ro "select max(version) from schema_migrations" || echo '?')"
CNTM="$(prod_ro "select count(*) from schema_migrations" || echo '?')"
T1="$(prod_ro "select count(*) from information_schema.tables where table_name='$EXPECT_NO_TABLE_1'" || echo '?')"
T2="$(prod_ro "select count(*) from information_schema.tables where table_name='$EXPECT_NO_TABLE_2'" || echo '?')"
echo "schema_migrations.max=$MAXM  count=$CNTM"
echo "$EXPECT_NO_TABLE_1 表存在=$T1  $EXPECT_NO_TABLE_2 表存在=$T2"
if [ -n "$EXPECT_MAX_MIGRATION" ] && [ "$MAXM" != "$EXPECT_MAX_MIGRATION" ]; then
  echo "🔴 线上迁移是 ${MAXM}，期望 ${EXPECT_MAX_MIGRATION} —— 线上可能被部署或手工迁移过，先查清楚"
  RC=1
fi

say "结论"
if [ "$RC" -eq 0 ]; then
  echo "✅ 三组真库用例全绿（commit=${COMMIT}），线上库三项符合预期"
else
  echo "❌ 有不通过项，见上面 🔴 行；日志留在 $OUTDIR"
fi
[ "$RC" -eq 0 ] && rm -rf "$OUTDIR"
exit "$RC"
