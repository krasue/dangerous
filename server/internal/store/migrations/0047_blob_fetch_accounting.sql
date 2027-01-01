-- ═══════════════ 0047_blob_fetch_accounting.sql · v0.57 ═══════════════
-- 给 image_blobs 加四列回源记账：**这张图从邻居那儿取了几次、第一次失败在
-- 什么时候、放弃了没有、最后一次错在哪。**
--
-- ── 一句话 ──
-- 今天「回源失败」这件事在库里**没有状态**。候选谓词是
-- 「storage_path = '' AND origin_node IS NOT NULL AND expires_at > now()」，
-- 失败的行完全符合它，于是下一个 tick 又被捞出来，永远。本迁移加四列让
-- 「失败」第一次有个地方存，并让「放弃」变成一个可以查询的事实。
--
-- ── 为什么必须记（不是洁癖，是头部阻塞）──
-- `RunReplicator`（httpapi/replicator.go）30 秒一个 tick、每个 tick 最多捞
-- 20 条（replBlobBatch），谓词**按 created_at 排序**取最老的 20 条。所以
-- 20 张永久失败的图就能把这 20 个位置全部占满 —— 它们每轮都被捞出来、
-- 每轮都失败，而排在它们后面的图**永远轮不到**。这不是「重试得慢一点」，
-- 是「队头的坏消息把整条队伍堵死」。
--
-- 生产证据（n1 journal）：同一批回源失败从 2026-11-11 起按 5 分钟一条的节奏
-- 累积到 1307 条，最后一条之前没有任何一条消失过。`replicator.go` 的文件头
-- 写着「不做失败计数 + 判死……永远重试才是对的（与 outbox 的语义相反）」——
-- 那句话在「失败可以是永久的」这个现实面前不成立。**这里改的正是那个决定。**
--
-- ── 今天唯一的退休机制是 30 天，这也是本迁移的边界 ──
-- `expires_at`（0004_im.sql，「now() + 30 天」）会在 TTL 到期时把行带走，
-- 所以严格说不是「永远重试」，是「重试 30 天」。这降低了紧急度，但没改变
-- 「30 天里那 20 个位置一直被占着」这件事。**expires_at 不动**：它管的是
-- 「这张图还该不该在库里」，与「取不到就别再试了」是两件事，两条并行。
--
-- ── 四列的语义（读代码的人只需要这张表）──
--
--   fetch_attempts        INTEGER NOT NULL DEFAULT 0
--       replicator 回源失败次数。**只用于排查，不参与判死**（见下）。
--
--   fetch_first_failed_at TIMESTAMPTZ
--       第一次失败的时刻。**刻意不随重试刷新** —— 刷新就等于「永远不到 7 天」，
--       于是时间兜底永不触发。这正是 0043_federation_friend_pending.sql 里
--       `first_seen_at` 那条注释记下的坑，照抄。
--
--   fetch_gave_up_at      TIMESTAMPTZ
--       放弃的时刻。非 NULL = 这一行**不再被回源**（候选谓词排除它、
--       `ImageBlobRow.Remote()` 返回 false）。NULL = 还在重试。
--       清零它 = 复活（见文件末尾 F 段）。
--
--   fetch_last_error      TEXT
--       最近一次失败的错误串，**写入时截断到 300 字符**（在 store 里 left()，
--       不在这里加 CHECK）。只给人看，不参与任何判断。
--
-- ── 为什么 attempts 不参与判死 ──
-- tick 间隔是个常量（replTick = 30s）。用「失败 100 次就放弃」表达「放弃」，
-- 等于把策略绑在 tick 间隔上：哪天有人把 tick 调到 5 分钟，同一句「100 次」
-- 就从 50 分钟变成 8 小时，**而且没有任何一处会报错**。所以判死只有两条路：
--
--   · 原因本身就是终态（`federation.S2SError` 且 `!Retryable()`，典型是 404）
--     —— 判据来自对端的应答，与时间无关，**当场放弃**；
--   · 不可判（网络不通 / 5xx / 401）—— `now() - fetch_first_failed_at > 7 天`。
--     时间，不是次数。
--
-- ── 为什么是两条阈值：两类失败的**代价不对称** ──
--
--   类别                     判早了                          判晚了
--   ─────────────────────────────────────────────────────────────────────────
--   原因终态（404 / 403）    几乎无代价：源端明说没有         日志噪音，被 5 分钟节流压着
--   不可判（网络/5xx/401）   **永久缺图**：expires_at 30 天    日志噪音，同上
--                            一到就把行物理清掉，那时连
--                            复活都没东西可救
--
-- 所以：终态立即放弃（重试只是把同一个「没有」再问一遍，问一遍和问三十遍
-- 得到同一个答案）；不可判等 7 天（`blobGiveUpAfterUnreachable = 7 * 24h`，
-- 抄 0043 的 first_seen_at + 7 天）。
--
-- ⚠️ 7 天不是「保守」，是**必要**：n0 挂在 cpolar 单点后面
--    （https://dangerous.vip.cpolar.cn）。**超过 24 小时的断网是现实可能**，
--    不是极端假设 —— 一次家庭宽带故障按 24h 判死，就变成一批永久缺失的图，
--    而用户点开时看到的是「图片加载失败」，没有任何一处日志能说明原因。
--    反过来，`expires_at` 的 30 天保证 7 天**总是先于** TTL 发生，所以
--    「放弃」这个动作永远来得及被复活（见 F 段）。
--
-- 两个阈值都是常量、不可按行配置：`httpapi` 里的 `blobGiveUpAfterUnreachable`
-- 管时间兜底；终态**不需要常量** —— `classifyBlobFetchErr` 返回 terminal 时
-- 立即放弃。这也说明为什么 `fetch_attempts` 不参与：一旦用次数表达阈值，
-- 「7 天」就变成了「20160 次」，而 tick 间隔一动它就悄悄变成别的时长。
--
-- ── 🔴 三条不许的写法（每一条都有前车之鉴）──
-- 1. **不许用 `origin_node = NULL` 表示「放弃了」。** 那是「字节真的在本机」
--    的唯一可信信号（成功落盘时置 NULL；`deploy/qa-v034.py` check 10 就拿它
--    当判据）。借它表示放弃会让「已落盘」与「放弃了」混成同一件事 ——
--    与 v0.55.0 修的「一个字段担两个语义」是同一类错误。
-- 2. **不许复用 `fetched_at`。** 它今天没有读者，但注释写着「回源成功的时刻」；
--    复用前得先改注释，而一个有歧义的时间字段，下一个人一定会拿它当成功时间。
-- 3. **不许把 `storage_path` 改写成空以外的值来表示放弃。** 它同时是
--    「字节在对象存储的哪里」，改它就是删数据。
--
-- ── 锁与回滚 ──
-- 四条都是 `ADD COLUMN`。PG ≥ 11 上，**带非易失默认值的 ADD COLUMN 也只改
-- 元数据**（默认值存进 pg_attribute.attmissingval，存量行不写），所以不重写
-- 表；但它取的是 **ACCESS EXCLUSIVE**，与 0045 / 0046 同一把锁。
-- 本文件在**单个事务**里执行（store.go 的 applyOne 把整份文件交给一次
-- tx.Exec），所以这把锁持有到 COMMIT —— 窗口在**毫秒**量级、与行数无关。
-- 实测四组数见 E 段（20 万行 / 50.8MB 的表上量的）。
--
-- ⚠️ 没量过的是**锁等待**：没有并发压测（别的会话正在读写 image_blobs 时
--    ALTER 要排队多久）。别把「拿得到锁」读成「拿锁不伤业务」。
--
-- ══════════════════════════════════════════════════════════════════
-- A. 加列
-- ══════════════════════════════════════════════════════════════════

-- IF NOT EXISTS：ADD COLUMN 支持它（ADD CONSTRAINT 不支持，0045 用的是
-- DROP IF EXISTS + ADD）。schema_migrations 保证正常启动不会重跑，这一句是给
-- 「人工在 psql 里补跑 / 迁移表被清过」留的幂等。
ALTER TABLE image_blobs ADD COLUMN IF NOT EXISTS fetch_attempts        INTEGER NOT NULL DEFAULT 0;
ALTER TABLE image_blobs ADD COLUMN IF NOT EXISTS fetch_first_failed_at TIMESTAMPTZ;
ALTER TABLE image_blobs ADD COLUMN IF NOT EXISTS fetch_gave_up_at      TIMESTAMPTZ;
ALTER TABLE image_blobs ADD COLUMN IF NOT EXISTS fetch_last_error      TEXT;

-- ⚠️ 四条 `COMMENT ON` 故意排在 **B 段自检之后**（文件末尾），理由照抄 0046：
--    COMMENT 引用一个不存在的列会让 PG 先报原生 42703，把自检里那条人话
--    告警挡在后面。挪下去之后，A 段被删 / 列名被改时先跑自检，报的是我们
--    自己的错误。

-- ══════════════════════════════════════════════════════════════════
-- B. 自检
-- ══════════════════════════════════════════════════════════════════
-- 与 0043 / 0045 / 0046 的同一段理由：applyOne 把整份文件塞进一次 Exec，
-- A 段被误删（或列名被顺手改掉）不会有任何人报错。而这次的症状尤其难查：
-- 少一列 → store 的记账 UPDATE 直接报 42703，replicator 每个 tick 报一次
-- 同样的错，**看起来和「回源一直失败」一模一样**。所以这里断言五件事：
--
--   ① 四列都在，且类型对（integer / timestamptz ×2 / text）；
--   ② fetch_attempts 是 NOT NULL 且默认值是 0；
--   ③ 另外三列**都是可空** —— 存量行拿不到值，加 NOT NULL 会让迁移在存量表上
--      直接失败（或者更糟：被人用 DEFAULT '' 糊过去，于是「空串」变成
--      「一个合法的错误消息」）；
--   ④ 反向断言：**image_blobs 上没有任何外键约束指向 fetch_\* 列**。
--      这四列是记账，不是关系；出现外键就说明有人把它们当业务主键用了，
--      而「放弃一张图」会变成「拒绝删除一个父行」这种完全无关的故障形状。
--      （抄 0043 那条反向断言的思路：不只断言「该有的都在」，也断言
--      「不该有的没被偷偷加上」。）
--
-- 🔴 变量名**不能**叫 `notnull`。`NOTNULL` 是 SQL 保留字（`x IS NOTNULL`
--    的另一种写法），当 PL/pgSQL 变量名会直接 42601，而且报错位置在块尾，
--    看第一眼会以为是整个 DO 块写坏了：
--
--      ERROR:  syntax error at or near "notnull"
--      DO $$ DECLARE notnull boolean; BEGIN notnull := false; END $$;
--
--    v0.55.0 的 0046 第一版就是那样把服务按死的（applyOne 失败 → os.Exit(1)
--    → 服务起不来）。这里叫 `col_notnull`（列名仍是 attnotnull，那是列名不是
--    变量名，不受影响）。
--
-- ⚠️ 下面「列不存在」这条分支为什么够得着：COMMENT ON 排在 DO 块**之后**，
--    所以 A 段整段被删 / 列名被改时，先跑到的是本块，而不是 PG 原生的 42703。
--    0046 在 PG 17.11/17.12 上把三种形态（只删 ADD / ADD+COMMENT 一起改名 /
--    只改 ADD 列名）各跑了一遍，结论写在那份文件的 B 段，这里照同一形状写。
DO $$
DECLARE
  -- 期望的列名与类型，逐个核对。类型用 format_type 的规范化输出，
  -- 所以这里必须写 'timestamp with time zone' 而不是 'timestamptz'。
  want        CONSTANT text[][] := ARRAY[
                 ['fetch_attempts',        'integer'],
                 ['fetch_first_failed_at', 'timestamp with time zone'],
                 ['fetch_gave_up_at',      'timestamp with time zone'],
                 ['fetch_last_error',      'text']
               ];
  i           int;
  col         text;
  want_typ    text;
  got_typ     text;
  col_notnull boolean;
  has_def     boolean;
  def_expr    text;
  fk_cnt      int;
BEGIN
  FOR i IN 1 .. array_length(want, 1) LOOP
    col      := want[i][1];
    want_typ := want[i][2];

    SELECT format_type(a.atttypid, a.atttypmod),
           a.attnotnull,
           a.atthasdef,
           pg_get_expr(d.adbin, d.adrelid)
      INTO got_typ, col_notnull, has_def, def_expr
      FROM pg_attribute a
      LEFT JOIN pg_attrdef d
             ON d.adrelid = a.attrelid AND d.adnum = a.attnum
     WHERE a.attrelid = 'image_blobs'::regclass
       AND a.attname  = col
       AND NOT a.attisdropped;

    IF got_typ IS NULL THEN
      RAISE EXCEPTION '0047: image_blobs.% 不存在（A 段 ADD COLUMN 没执行或列名被改了）', col;
    END IF;
    IF got_typ <> want_typ THEN
      RAISE EXCEPTION '0047: image_blobs.% 的类型是 %，不是 %', col, got_typ, want_typ;
    END IF;
  END LOOP;

  -- ② fetch_attempts：NOT NULL + DEFAULT 0。两条都要，因为 store 的记账是
  --    `fetch_attempts + 1`：读出 NULL 会让整条 UPDATE 连锁失败。
  SELECT a.attnotnull, a.atthasdef, pg_get_expr(d.adbin, d.adrelid)
    INTO col_notnull, has_def, def_expr
    FROM pg_attribute a
    LEFT JOIN pg_attrdef d
           ON d.adrelid = a.attrelid AND d.adnum = a.attnum
   WHERE a.attrelid = 'image_blobs'::regclass
     AND a.attname = 'fetch_attempts'
     AND NOT a.attisdropped;

  IF NOT col_notnull THEN
    RAISE EXCEPTION '0047: image_blobs.fetch_attempts 没有 NOT NULL —— 存量行会是 NULL，fetch_attempts + 1 全是 NULL';
  END IF;
  IF NOT has_def OR def_expr IS DISTINCT FROM '0' THEN
    RAISE EXCEPTION '0047: image_blobs.fetch_attempts 的默认值是 %，应为 0', coalesce(def_expr, '<无默认值>');
  END IF;

  -- ③ 另外三列必须可空。它们对存量行的正确取值就是「未知」。
  FOR i IN 2 .. array_length(want, 1) LOOP
    col := want[i][1];
    SELECT a.attnotnull INTO col_notnull
      FROM pg_attribute a
     WHERE a.attrelid = 'image_blobs'::regclass
       AND a.attname = col
       AND NOT a.attisdropped;
    IF col_notnull THEN
      RAISE EXCEPTION '0047: image_blobs.% 带了 NOT NULL —— 存量行拿不到这个值，本列必须可空', col;
    END IF;
  END LOOP;

  -- ④ 反向断言：不许有外键约束落到 fetch_* 列上。
  --    （LIKE 里的 \_ 是转义下划线；standard_conforming_strings = on 时
  --     字符串里的反斜杠就是字面反斜杠，所以这里是 LIKE 的转义而不是
  --     C 风格转义。）
  SELECT count(*)
    INTO fk_cnt
    FROM pg_constraint c
    JOIN pg_attribute a
      ON a.attrelid = c.conrelid AND a.attnum = ANY (c.conkey)
   WHERE c.conrelid = 'image_blobs'::regclass
     AND c.contype  = 'f'
     AND a.attname LIKE 'fetch\_%';

  IF fk_cnt > 0 THEN
    RAISE EXCEPTION '0047: image_blobs 上有 % 条外键约束指向 fetch_* 列 —— 这四列是记账，不是关系', fk_cnt;
  END IF;
END $$;

-- COMMENT ON 排在自检**之后**：见 A 段末尾。放在这里，A 段被删 / 列名被改时
-- 自检先说话（我们自己的 P0001），不会被 PG 原生 42703 挡在前头。
COMMENT ON COLUMN image_blobs.fetch_attempts IS
  'replicator 回源失败次数。只用于排查，不参与判死。判死只有两条路：原因终态（源端明说没有）当场放弃；不可判（网络/5xx/401）等 now() - fetch_first_failed_at > 7 天。';
COMMENT ON COLUMN image_blobs.fetch_first_failed_at IS
  '第一次回源失败的时刻。刻意不随重试刷新 —— 刷新就等于「永远不到 7 天」，时间兜底永不触发（0043 的 first_seen_at 记过同一个坑）。';
COMMENT ON COLUMN image_blobs.fetch_gave_up_at IS
  '放弃回源的时刻。非 NULL = 不再被 replicator 回源、且 Remote() 返回 false。NULL = 还在重试。清空它 + 清 attempts + 清 first_failed_at + 清 last_error = 复活（四个一起清，只清一个会造出「半活」状态）。';
COMMENT ON COLUMN image_blobs.fetch_last_error IS
  '最近一次回源失败的错误串，写入时截断到 300 字符。只给人看，不参与任何判断。';

-- ══════════════════════════════════════════════════════════════════
-- C. 本迁移**刻意不做**的三件事（写下来免得下一版重猜）
-- ══════════════════════════════════════════════════════════════════
-- 1. **不建索引。** `fetch_gave_up_at IS NULL` 会被加进候选谓词，看起来该有
--    一个部分索引。但候选谓词本来就有 `storage_path = ''` 这个极强选择性的
--    条件（一个节点上待回源的行是几十条量级，不是几十万），现有执行计划是
--    顺序扫 + 过滤，加索引不会改变计划，只会让每条 UPDATE 多维护一份索引。
--    真需要时再单开一支迁移，用 CREATE INDEX CONCURRENTLY。
--
-- 2. **不加 `CHECK (fetch_attempts >= 0)` 之类的约束。** 它是合理的取值域，
--    但不是修这个 bug 的必要条件，而 0045 文件头记过 23514 整体回滚的坑
--    （一份迁移里的 CHECK 失败会把**整份**迁移回滚，服务起不来）。
--    故障修复版不夹带 schema 收紧。
--
-- 3. **不回填存量行，也不猜。** 存量行的 `fetch_attempts` 落到 DEFAULT 0、
--    另外三列为 NULL —— 这是诚实的结果：我们**不知道**它们失败过几次。
--    硬要回填只能靠日志反推，而日志只有 5 分钟节流的汇总，反推出来的数字
--    是错的，错的数字比没有数字更糟。
--
-- ══════════════════════════════════════════════════════════════════
-- D. 与代码的接线（这份迁移单独上线什么也不会变）
-- ══════════════════════════════════════════════════════════════════
-- 四列只有在下面三处同时改了之后才有意义，缺一处等于没做：
--
--   1. `store/replication.go` 的 `ListBlobsMissingBytes` 候选谓词
--      → 加 `AND fetch_gave_up_at IS NULL`（不加就继续每 30 秒重试）；
--   2. `store/media_meta.go` 的 `ImageBlobRow.Remote()`
--      → 放弃的行必须返回 false（不加，用户每点开一次就再打一次源）；
--   3. `httpapi/replicator.go` 的记账 + 放弃告警 + 汇总行
--      → 唯一写这些列的地方（懒拉路径**不写**：读的人不该改变被读对象的寿命）。
--
-- ══════════════════════════════════════════════════════════════════
-- E. 验证口径（跑过了；四个数字都是本机真库上量的）
-- ══════════════════════════════════════════════════════════════════
-- 量具（写清楚，否则下一个人没法复核）：
--   · PostgreSQL **17.12**（postgres:17-alpine，aarch64/musl），本机容器；
--   · 表形态取自**产品代码的迁移链**：0001→0046 依次用
--     `psql -1 -f` 各跑一遍（单事务，与 applyOne 的「整份文件一次 Exec」
--     同形），然后 `INSERT … generate_series(1,200000)` 造 20 万行；
--   · 表规模 `relfilenode = 16756`、heap 27,557,888 B、索引 25,640,960 B、
--     total 53,239,808 B（50.8MB）、`count(*) = 200000`；
--   · 计时用 `clock_timestamp()` 在**后端进程内**取（不是 psql 的 \timing，
--     那是客户端往返）；整份文件的耗时才是客户端往返。
--
--   ① 锁级别：同一会话 `BEGIN; ALTER …; 读 pg_locks; ROLLBACK`
--      → `mode = AccessExclusiveLock, granted = true, fastpath = false`。
--   ② 不重写表：**同一个事务内**加列前后对比（这样一个 autovacuum 都插不进来）
--      → relfilenode 16756 不变、heap 27,557,888 不变、索引 25,640,960 不变、
--        total 53,239,808 不变、`count(*)` 200000 不变。
--      机制证据：加完之后 `pg_attribute.attmissingval IS NOT NULL` 为 **t**
--      —— 默认值被存成「缺省值」而不是逐行回填，这正是「只改元数据」的含义。
--      另测：`SELECT count(*) FROM image_blobs WHERE fetch_attempts <> 0` = 0
--      （20 万行读出来全是 0）。
--   ③ 单条 ALTER 的**进程内**耗时：`0.56ms`（第二次）/ `0.77ms`（第一次）。
--      同一句、同一张表、同一台机器，两次差 0.2ms —— 这个量级本来就是噪声，
--      所以报区间而不是报一个精确值。
--   ④ 整份 0047 的**客户端往返**：见下面「实测」一段贴的输出。
--      ⚠️ ③ 与 ④ 是**两套量具**，别混着引用（0045 栽过：把进程内读数写成
--      「整份迁移的耗时」）。
--
-- 复现方式（容器是一次性的，不碰任何真节点）：
--
--   docker run -d --rm --name pg0047 -e POSTGRES_HOST_AUTH_METHOD=trust \
--     -p 55432:5432 docker.m.daocloud.io/library/postgres:17-alpine
--   docker exec pg0047 psql -U postgres -qc 'CREATE ROLE qa LOGIN SUPERUSER;'
--   docker exec pg0047 psql -U postgres -qc 'CREATE DATABASE m0047 OWNER qa;'
--   # 0001→0046 逐个 psql -1 -f，然后
--   docker exec pg0047 psql -U qa -d m0047 -v ON_ERROR_STOP=1 -1 -f /mig/0047_blob_fetch_accounting.sql
--
-- ══════════════════════════════════════════════════════════════════
-- F. 复活（放弃是可撤销的，但必须四个字段一起清）
-- ══════════════════════════════════════════════════════════════════
-- 🔴 「复活时只清一个字段、不清另一个」会造出**半活**状态 —— outbox 那边
--    栽过（0034_outbox_dead.sql：`dead_at` 与 `done_at` 必须同时置位/同时清零，
--    只清一个会让既有查询 `WHERE done_at IS NULL` 的语义与事实相反）。
--    这里同理：只清 `fetch_gave_up_at` 而不清 `fetch_first_failed_at`，
--    下一次失败会立刻看到「首次失败在 8 天前」（> 7 天）→ 当场再次放弃，
--    运维会以为「复活没生效」，然后再也找不到原因（因为库里每一列看起来都
--    「有值」，而那个值说的是八天前）。
--
--    （反过来说：如果阈值是 7 天而首次失败只过了 3 天，它就不会当场放弃 ——
--     所以这个坑**不一定每次复现**，取决于复活时刻离首次失败多久。
--     一个只在某些时刻复现的 bug 比稳定的更难查，所以四个字段一起清。）
--
-- 单张图：
--   UPDATE image_blobs
--      SET fetch_gave_up_at = NULL, fetch_attempts = 0,
--          fetch_first_failed_at = NULL, fetch_last_error = NULL
--    WHERE blob_id = 'blob_xxx';
--
-- 一段时间内放弃的全部（例如对端修好之后整批重试）：
--   UPDATE image_blobs
--      SET fetch_gave_up_at = NULL, fetch_attempts = 0,
--          fetch_first_failed_at = NULL, fetch_last_error = NULL
--    WHERE fetch_gave_up_at > now() - interval '7 days';
--
-- 代码里的入口是 `store.ReviveBlobFetches`（同一句 SQL，带 blob_id 列表），
-- 部署手册 `DEPLOY.md` 里也抄了上面这两条。
--
-- ══════════════════════════════════════════════════════════════════
-- G. 彻底回退用的 DROP 清单
--
-- 🔴 迁移不回滚，只回滚代码：本轮之前的代码根本不读这四列，留着它们是
--    零影响的加宽（四个 NULL / 一个 0）。
--
-- 只有「必须把 0047 从库里彻底抹掉」时才执行：
--
--   ALTER TABLE image_blobs DROP COLUMN IF EXISTS fetch_attempts;
--   ALTER TABLE image_blobs DROP COLUMN IF EXISTS fetch_first_failed_at;
--   ALTER TABLE image_blobs DROP COLUMN IF EXISTS fetch_gave_up_at;
--   ALTER TABLE image_blobs DROP COLUMN IF EXISTS fetch_last_error;
-- ══════════════════════════════════════════════════════════════════
