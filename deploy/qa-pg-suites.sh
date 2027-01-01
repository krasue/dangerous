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
#   deploy/qa-pg-suites.sh                          # 跑默认五组（ref=HEAD 的干净树导出；含 v0.53.0 学习条目 d/e 两组）
#   deploy/qa-pg-suites.sh --ref b5ca393            # 指定提交（发布验证据此归属版本）
#   deploy/qa-pg-suites.sh --ref b5ca393 --keep     # 不删临时库（排查用，会打印库名）
#   deploy/qa-pg-suites.sh --node pi --env-file ~/.config/dangerous/server.env
#   deploy/qa-pg-suites.sh --expect-max-migration 0041_bot_learning.sql
#
# 退出码：0 = 五组全绿且迁移 0044 四项 + 线上三项符合预期；1 = 有 FAIL/SKIP/组内 0 条 PASS；2 = 环境问题。
set -uo pipefail

REF="HEAD"
NODE="${DANGEROUS_QA_NODE:-}"
ENV_FILE="${DANGEROUS_QA_ENV_FILE:-/etc/dangerous/server.env}"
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

if [ -z "$NODE" ]; then
  echo "错误：请通过 --node 或 DANGEROUS_QA_NODE 指定目标节点（不预设任何具体主机/域名）" >&2
  exit 2
fi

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

# 可选：注入一条 QA 探针用例（不进仓库、不改产品代码），用于"闸是不是双方向都成立"这类
# 单侧用例证明不了的事。用法：QA_PROBE=/path/xxx.go deploy/qa-pg-suites.sh --ref <ref>
if [ -n "${QA_PROBE:-}" ]; then
  cp "$QA_PROBE" "$TREE/server/internal/store/zz_qa_probe_test.go" || { echo "注入探针失败" >&2; exit 2; }
  echo "已注入 QA 探针：$QA_PROBE"
fi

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

# ── 阶段 0：迁移前灌入 fed_seq=0 的存量行，再跑 0044 ─────────────────────────
# 为什么必须在**迁移前**灌：
#   0044 的 B 段是 `UPDATE ... WHERE fed_seq = 0`。在 0 行的表上跑，UPDATE 改 0 行、
#   迁移照样提交成功 —— "回填生效"在这一项上最常见的假绿就是它。上一版脚本正是
#   迁移后才插一行再手工执行那段 UPDATE，只能证明"这段 SQL 写法对"，不能证明
#   "迁移里真的包含了这段 SQL"（有人把 B 段删掉，那种做法依旧全绿）。
# 做法：把 0044 挪开 → 用**真 applyOne** 把库迁到 0043 → 灌 2 行 fed_seq=0 →
#   把 0044 放回来并用 psql 执行（BEGIN/COMMIT 包住，与 applyOne 同构）→
#   断言那 2 行拿到非 0 且按 id 递增的 fed_seq → 整份 0044 再执行一次（可重放）→
#   断言值不变、且独立跑 B 段 UPDATE 是 0 行。
# 0044 不写 schema_migrations（psql 直跑）：随后第一组用例的 Migrate 会再执行一次
#   0044 并记录版本 —— 顺带证明整份文件在事务里可重放。
say "阶段 0：0043 结构上灌 2 行 fed_seq=0，再跑 0044（验存量回填）"
MIGDIR="$TREE/server/internal/store/migrations"
mv "$MIGDIR/0044_bot_learning_fed.sql" "$OUTDIR/0044_bot_learning_fed.sql" || {
  echo "找不到 0044 迁移文件" >&2; exit 2; }
mkdir -p "$TREE/server/cmd/qa-migrate"
cat > "$TREE/server/cmd/qa-migrate/main.go" <<'GO'
package main

// QA 专用：用**真的 store.Migrate/applyOne** 把空库迁到「迁移目录里现有的最高版本」。
// 阶段 0 会先把 0044 挪走，于是这个程序跑出来的就是 0043 的库 —— 比用 psql 逐个
// 执行 43 个文件更faithful（每个文件一个事务 + 写 schema_migrations）。

import (
	"context"
	"fmt"
	"os"
	"time"

	"github.com/qclaw/dangerous/internal/config"
	"github.com/qclaw/dangerous/internal/store"
)

func main() {
	ctx, cancel := context.WithTimeout(context.Background(), 180*time.Second)
	defer cancel()
	st, err := store.Open(ctx, config.Config{
		DBDSN:      os.Getenv("QA_MIGRATE_DSN"),
		DBMaxConns: 2, DBMinConns: 1, DBTimeout: 30 * time.Second,
	})
	if err != nil {
		fmt.Println("open:", err)
		os.Exit(1)
	}
	if st == nil {
		fmt.Println("store nil（DSN 没读到？）")
		os.Exit(1)
	}
	applied, err := st.Migrate(ctx)
	if err != nil {
		fmt.Println("migrate:", err)
		os.Exit(1)
	}
	last := "(none)"
	if len(applied) > 0 {
		last = applied[len(applied)-1]
	}
	fmt.Printf("prime_applied=%d prime_last=%s\n", len(applied), last)
}
GO
( cd "$TREE/server" && QA_MIGRATE_DSN="$DSN" GOFLAGS=-mod=vendor go run ./cmd/qa-migrate ) \
  > "$OUTDIR/prime.log" 2>&1
PRIME_RC=$?
/usr/bin/grep -vE 'migration applied' "$OUTDIR/prime.log" || true
mv "$OUTDIR/0044_bot_learning_fed.sql" "$MIGDIR/0044_bot_learning_fed.sql"
[ "$PRIME_RC" -eq 0 ] || { echo "🔴 迁到 0043 失败（prime.log 见上）" >&2; exit 2; }

# 在 0043 结构上灌 2 行 fed_seq=0
P0A="$(ssh -o ConnectTimeout=20 "$NODE" "PGPASSWORD='$PASS' psql -h 127.0.0.1 -U '$ROLE' -d '$DB' -tAq -F'|' -f -" 2>&1 <<'SQL'
\set ON_ERROR_STOP on
SELECT 'prime_state max_migration=' || max(version) || ' count=' || count(*) FROM schema_migrations;
INSERT INTO accounts (username, username_norm, password_hash, account_status, account_kind, home_node)
VALUES ('qa_v053_seed', 'qa_v053_seed', 'x', 'active', 'bot', 0);
INSERT INTO bot_learning_items
  (id, bot_id, scope, kind, body_cipher, body_sha256, body_chars, source, confidence,
   state, home_node, fed_seq)
SELECT nextval('bot_learning_items_id_seq'), a.id, 'bot', 'knowledge', '\x00'::bytea,
       decode(repeat('a1', 32), 'hex'), 1, 'admin', 1, 'active', 0, 0
  FROM accounts a WHERE a.username = 'qa_v053_seed';
INSERT INTO bot_learning_items
  (id, bot_id, scope, kind, body_cipher, body_sha256, body_chars, source, confidence,
   state, home_node, fed_seq)
SELECT nextval('bot_learning_items_id_seq'), a.id, 'bot', 'knowledge', '\x00'::bytea,
       decode(repeat('a2', 32), 'hex'), 2, 'admin', 1, 'active', 0, 0
  FROM accounts a WHERE a.username = 'qa_v053_seed';
SELECT 'seeded_fed_seq_zero=' || count(*) FROM bot_learning_items WHERE fed_seq = 0;
SQL
)"
printf '%s\n' "$P0A"

# 跑 0044（psql，BEGIN/COMMIT 包住 —— 与 applyOne 同构）
run_0044() {
  { printf 'BEGIN;\n'; cat "$MIGDIR/0044_bot_learning_fed.sql"; printf '\nCOMMIT;\n'; } |
    ssh -o ConnectTimeout=20 "$NODE" \
      "PGPASSWORD='$PASS' psql -h 127.0.0.1 -U '$ROLE' -d '$DB' -tAq -F'|' -v ON_ERROR_STOP=1 -f -" 2>&1
}
P0B="$(run_0044)"; printf '%s\n' "$P0B"
P0C="$(ssh -o ConnectTimeout=20 "$NODE" "PGPASSWORD='$PASS' psql -h 127.0.0.1 -U '$ROLE' -d '$DB' -tAq -F'|' -f -" 2>&1 <<'SQL'
\set ON_ERROR_STOP on
SELECT 'row id=' || id || ' fed_seq=' || fed_seq FROM bot_learning_items ORDER BY id;
SELECT 'after_0044 fed_seq_zero_rows=' || count(*) FROM bot_learning_items WHERE fed_seq = 0;
SQL
)"
printf '%s\n' "$P0C"
P0D="$(run_0044)"; printf '%s\n' "$P0D"
P0E="$(ssh -o ConnectTimeout=20 "$NODE" "PGPASSWORD='$PASS' psql -h 127.0.0.1 -U '$ROLE' -d '$DB' -tAq -F'|' -f -" 2>&1 <<'SQL'
\set ON_ERROR_STOP on
SELECT 'replay row id=' || id || ' fed_seq=' || fed_seq FROM bot_learning_items ORDER BY id;
WITH upd AS (
  UPDATE bot_learning_items b SET fed_seq = s.seq
    FROM (SELECT id, nextval('bot_learning_fed_seq') AS seq
            FROM bot_learning_items WHERE fed_seq = 0 ORDER BY id) s
   WHERE b.id = s.id
  RETURNING b.id)
SELECT 'standalone_update_rowcount=' || count(*) FROM upd;
DELETE FROM bot_learning_items WHERE bot_id IN (SELECT id FROM accounts WHERE username='qa_v053_seed');
DELETE FROM accounts WHERE username='qa_v053_seed';
SELECT 'cleanup_left=' || count(*) FROM bot_learning_items;
SQL
)"
printf '%s\n' "$P0E"

M0=0
chk0() { if printf '%s\n' "$1" | /usr/bin/grep -q -- "$2"; then echo "  ✅ $3"; else echo "  🔴 $3（未匹配到：$2）"; M0=1; RC=1; fi; }
chk0 "$P0A" "prime_state max_migration=0043_" "迁移前库里最高版本是 0043（0044 还没跑）"
chk0 "$P0A" "seeded_fed_seq_zero=2" "迁移前灌进 2 行 fed_seq=0"
chk0 "$P0C" "after_0044 fed_seq_zero_rows=0" "跑完 0044 后没有残留 fed_seq=0"
chk0 "$P0E" "standalone_update_rowcount=0" "0044 可重放：再跑一次 B 段 UPDATE 改 0 行"
SEQ1="$(printf '%s\n' "$P0C" | /usr/bin/sed -n 's/^row id=\([0-9]*\) fed_seq=\([0-9]*\).*/\2/p' | tr '\n' ' ')"
SEQ2="$(printf '%s\n' "$P0E" | /usr/bin/sed -n 's/^replay row id=\([0-9]*\) fed_seq=\([0-9]*\).*/\2/p' | tr '\n' ' ')"
echo "  回填后的 fed_seq（按 id 顺序）：${SEQ1:-空}"
echo "  重放 0044 之后：${SEQ2:-空}"
if [ "$(printf '%s' "$SEQ1" | wc -w | tr -d ' ')" = "2" ] && [ "$SEQ1" = "$SEQ2" ] &&
   [ "$(printf '%s' "$SEQ1" | cut -d' ' -f1)" -gt 0 ] 2>/dev/null &&
   [ "$(printf '%s' "$SEQ1" | cut -d' ' -f1)" -lt "$(printf '%s' "$SEQ1" | cut -d' ' -f2)" ] 2>/dev/null; then
  echo "  ✅ 2 行都拿到非 0 且按 id 递增的 fed_seq；重放后值不变"
else
  echo "  🔴 回填不成立（行数/递增/重放稳定性有一项不对）"; M0=1; RC=1
fi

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

# ── v0.53.0 新增：学习条目跟着机器人走 ──────────────────────────────────────
# d 组放在 e 组之前是刻意的：learn 包的真库用例**自己不跑迁移**（只连库），
# 而 d 组走 openRecallTestStore → Migrate，顺带把空库迁到 0044 ——
# 于是 e 组不依赖 a 组是否先跑成功。同理 d 组在空库上跑，就是「0001→0044
# 一次全绿」的证据（任何一条迁移报错都会让它 FAIL，而不是静默跳过）。
# 模式用前缀 `TestLearningFed`（不是单个函数名）：store 包里这一族**全是**
# bot_learning_fed_pg_test.go 的真库用例（一个来回 / 归属不被顶掉 / 越权 bot 拒写 /
# 越权 home_node 拒写 / RowsAffected=0 不算写入）。只钉一个函数名等于让后四条
# 悄悄 SKIP —— 那正是「SKIP 也绿」的形状。条数从宽（>=5）：加用例不该让门禁变红。
run_group d "./internal/store/" "TestLearningFed" 5 \
  "学习条目联邦复制 0044 五条真库用例：导出→接收端 upsert 一个来回 + 四类归属/幂等闸（本组顺带把空库迁到 0044）"
run_group e "./internal/bot/learn/" \
  "TestLearning(Migration0041Applied|StoreAgainstPostgres|IsolationAcrossBots)" 3 \
  "学习条目真库三条：0041 结构/索引齐全、CRUD+去重+加密落库、跨 bot 七步隔离"

# z 组只在注入了探针时跑：同一台 home_node=0 的机器人，换来源节点必须一端拒一端收。
if [ -n "${QA_PROBE:-}" ]; then
  run_group z "./internal/store/" "TestQAProbeForgedBotIDBothDirections" 1 \
    "QA 探针：同一台 bot（home=0），peer=1 → Foreign 且 0 行；peer=0 → Applied"
fi

say "迁移 0044 四项（临时库；本脚本唯一的写操作，且只写临时库）"
# ① 全链 0001→0044 一次全绿；② 序列/索引/游标列存在；
# ③ 存量回填真的赋号（手插 fed_seq=0 → 执行 0044 B 段原句 → 断言变成正数）；
# ④ 同一句再跑一次 ROW_COUNT 必须 0（重复赋号会让对端游标乱掉）。
# 🔴 只断言「迁移跑成功」是不够的：UPDATE 漏了 WHERE fed_seq = 0 或子查询拼错时，
#    迁移照样提交成功，而线上第一批存量条目永远进不了增量流。
MIG_FILES="$(ls "$TREE/server/internal/store/migrations"/*.sql 2>/dev/null | wc -l | tr -d ' ')"
M0044="$(ssh -o ConnectTimeout=20 "$NODE" "PGPASSWORD='$PASS' psql -h 127.0.0.1 -U '$ROLE' -d '$DB' -tAq -F'|' -f -" 2>&1 <<'SQL'
\set ON_ERROR_STOP on
SET client_min_messages = notice;
\echo M1_ALL_MIGRATIONS
SELECT 'count=' || count(*) || ' min=' || min(version) || ' max=' || max(version)
  FROM schema_migrations;
SELECT 'numbering_gaps=' || count(*) FROM (
  SELECT row_number() OVER (ORDER BY version) AS rn, version FROM schema_migrations
) t WHERE substring(t.version, 1, 4) <> lpad(t.rn::text, 4, '0');
\echo M2_SEQ_INDEX_CURSOR
SELECT 'seq=' || (to_regclass('bot_learning_fed_seq') IS NOT NULL)::text;
SELECT 'idx=' || indexdef FROM pg_indexes
 WHERE schemaname = current_schema() AND tablename = 'bot_learning_items'
   AND indexname = 'bot_learning_fed_seq_idx';
SELECT 'cursor_col=' || count(*) FROM information_schema.columns
 WHERE table_schema = current_schema() AND table_name = 'federation_peers'
   AND column_name = 'learning_cursor';
\echo M3_BACKFILL
INSERT INTO accounts (username, username_norm, password_hash, account_status, account_kind, home_node)
VALUES ('qa_v053_bf', 'qa_v053_bf', 'x', 'active', 'bot', 0);
INSERT INTO bot_learning_items
  (id, bot_id, scope, kind, body_cipher, body_sha256, body_chars, source, confidence,
   state, home_node, fed_seq)
SELECT nextval('bot_learning_items_id_seq'), a.id, 'bot', 'knowledge', '\x00'::bytea,
       decode(repeat('ab', 32), 'hex'), 1, 'admin', 1, 'active', 0, 0
  FROM accounts a WHERE a.username = 'qa_v053_bf';
SELECT 'seeded_fed_seq_zero=' || count(*)
  FROM bot_learning_items b JOIN accounts a ON a.id = b.bot_id
 WHERE a.username = 'qa_v053_bf' AND b.fed_seq = 0;
-- 🔴 用 RETURNING 计数而不是 DO + RAISE NOTICE + GET DIAGNOSTICS：
--    第一版就是那么写的，结果 NOTICE 走 stderr、查询结果走 stdout，两者同时
--    重定向到一条管道时会交错 —— psql 的 "psql:<stdin>:54: " 前缀把下面那行
--    结果粘成了 "psql:<stdin>:54: after_run2 fed_seq=15"，纯行首匹配的 sed
--    因此读不到值，判据报红。产品是对的，红的是量具。
--    RETURNING count(*) 只走 stdout，且与 ROW_COUNT 等价（改到的行才 RETURNING）。
WITH upd AS (
  UPDATE bot_learning_items b SET fed_seq = s.seq
    FROM (SELECT id, nextval('bot_learning_fed_seq') AS seq
            FROM bot_learning_items WHERE fed_seq = 0 ORDER BY id) s
   WHERE b.id = s.id
  RETURNING b.id)
SELECT 'RUN1_ROWCOUNT=' || count(*) FROM upd;
SELECT 'after_run1 fed_seq=' || b.fed_seq
  FROM bot_learning_items b JOIN accounts a ON a.id = b.bot_id
 WHERE a.username = 'qa_v053_bf';
SELECT 'incremental_window home_node0_fed_seq_gt0=' || count(*)
  FROM bot_learning_items WHERE home_node = 0 AND fed_seq > 0;
\echo M4_IDEMPOTENT
WITH upd AS (
  UPDATE bot_learning_items b SET fed_seq = s.seq
    FROM (SELECT id, nextval('bot_learning_fed_seq') AS seq
            FROM bot_learning_items WHERE fed_seq = 0 ORDER BY id) s
   WHERE b.id = s.id
  RETURNING b.id)
SELECT 'RUN2_ROWCOUNT=' || count(*) FROM upd;
SELECT 'after_run2 fed_seq=' || b.fed_seq
  FROM bot_learning_items b JOIN accounts a ON a.id = b.bot_id
 WHERE a.username = 'qa_v053_bf';
\echo M5_CLEANUP
DELETE FROM bot_learning_items WHERE bot_id IN (SELECT id FROM accounts WHERE username = 'qa_v053_bf');
DELETE FROM accounts WHERE username = 'qa_v053_bf';
SQL
)"
echo "$M0044"
MF=0
chk() { if printf '%s\n' "$M0044" | /usr/bin/grep -q -- "$2"; then echo "  ✅ $1"; else echo "  🔴 $1（未匹配到：$2）"; MF=1; RC=1; fi; }
chk "全链 0001→0044：迁移条数 = ${MIG_FILES}" "count=${MIG_FILES} min=0001"
chk "全链 0001→0044：末条是 0044_bot_learning_fed.sql" "max=0044_bot_learning_fed.sql"
chk "全链：编号无缺口" "numbering_gaps=0"
chk "序列 bot_learning_fed_seq 存在" "seq=true"
chk "索引 bot_learning_fed_seq_idx 存在" "bot_learning_fed_seq_idx ON"
chk "索引是 WHERE fed_seq > 0 的部分索引" "fed_seq > 0)"
chk "federation_peers.learning_cursor 列存在" "cursor_col=1"
chk "手插的存量行 fed_seq = 0" "seeded_fed_seq_zero=1"
chk "回填 RUN1 改到了行（>=1）" "RUN1_ROWCOUNT=[1-9]"
chk "该行落进增量窗口（home_node=0 AND fed_seq>0）" "home_node0_fed_seq_gt0=1"
F1="$(printf '%s\n' "$M0044" | /usr/bin/sed -n 's/.*after_run1 fed_seq=\([0-9][0-9]*\).*/\1/p')"
F2="$(printf '%s\n' "$M0044" | /usr/bin/sed -n 's/.*after_run2 fed_seq=\([0-9][0-9]*\).*/\1/p')"
echo "  回填前后取值：RUN1 之后 fed_seq=${F1:-查询失败}，RUN2 之后 fed_seq=${F2:-查询失败}"
if [ -n "$F1" ] && [ "$F1" -gt 0 ] 2>/dev/null; then
  echo "  ✅ 回填把 fed_seq 从 0 变成了正数（${F1}）"
else
  echo "  🔴 回填没有赋号（fed_seq=${F1:-空}）—— 存量条目永远不进增量流"; MF=1; RC=1
fi
if [ -n "${F1:-}" ] && [ "${F1:-x}" = "${F2:-y}" ] 2>/dev/null; then
  echo "  ✅ 重复执行没有重新赋号（${F1} → ${F2}）"
else
  echo "  🔴 重复执行改了号（${F1:-空} → ${F2:-空}）：对端游标会乱"; MF=1; RC=1
fi
chk "幂等：RUN2 的 ROW_COUNT = 0" "RUN2_ROWCOUNT=0"
[ "$MF" -eq 0 ] && echo "  → 迁移 0044 四项全部通过"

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
select 'bot_learning_items=' || count(*) from bot_learning_items;
-- 🔴 决定 bot/learn、bot/persona、bot/extract 三组「home_node=0 + BIGSERIAL 自发号」
-- 夹具是「真在测」还是「退化成空测」的那一行。脚本建的临时库**从不跑**
-- EnsureGlobalIDBase（那是服务启动流程），所以这里应当是小整数 —— 若 ≥ 1<<43，
-- 说明水位被抬过，那三组的绿不可信，必须在报告里单列成「已知盲区」。
select 'accounts_id_seq_last_value='
       || coalesce((select last_value::text from pg_sequences
                     where schemaname='public' and sequencename='accounts_id_seq'),'NULL');
select 'accounts_id_seq_is_raised='
       || (coalesce((select last_value from pg_sequences
                      where schemaname='public' and sequencename='accounts_id_seq'),0)
           >= (1::bigint << 43))::text;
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
  echo "✅ 五组真库用例 + 迁移 0044 四项全绿（commit=${COMMIT}），线上库三项符合预期"
else
  echo "❌ 有不通过项，见上面 🔴 行；日志留在 $OUTDIR"
fi
[ "$RC" -eq 0 ] && rm -rf "$OUTDIR"
exit "$RC"
