-- ═══════════ 0043_federation_friend_pending.sql · 孤儿好友关系挂起表 ═══════════
-- federation_friend_pending：好友关系「落到本地但引用的人还没到」时先存这里，
-- 账号副本到达后立刻重放；超过 7 天仍应用不了的标 dead 并进 WARN + 计数。
--
-- ── 一句话 ──
-- 一条跨节点好友关系要落库，前提是**两端账号在本地都有行**（friendships 的
-- 两个外键都指向 accounts）。这个前提在两种情况下不成立：
--
--   1. **正常时序**：关系先到、账号副本后到。毫秒到分钟级，迟早会好。
--   2. **脏数据**：对端把那个人硬删了，这条关系永远不会好。
--
-- 这两种当时**分不开** —— 都是 SQLSTATE 23503，都表现为「引用的账号不存在」。
-- 能分开它们的只有时间：等一会儿就好了的是 1，等到天荒地老还不好的是 2。
-- 所以这里的做法是「先挂起、能重放就重放、久了判死并让它可见」，
-- 而不是在 23503 那一瞬间猜它属于哪一类。
--
-- ── 为什么必须有这张表（而不是「跳过就算了」）──
-- 跳过等于把「卡死」换成「静默丢」：用户看到的是「加了好友，对方那边永远没有」，
-- 而任何日志里都只有一行 WARN 计数。好友关系是所有私聊权限的根
-- （⑥ AreFriends 的判据），丢了它 = 这个人永远收不到对方的消息。
-- 挂起表是**把这条关系记住**，让它有机会在账号到达时被补上。
--
-- ── 为什么这张表**故意没有外键** ──
-- 表里存的正是一批**还不存在的 id**。加 `REFERENCES accounts(id)` 会让这张表
-- 在唯一需要它的时候（引用不存在）根本写不进去 —— 迁移报绿、插入报 23503，
-- 而那条 23503 会被同一段代码当成「账号还没到」再挂起一次，形成自指的循环。
-- 同样不加 `REFERENCES federation_peers(node_id)`：对端被移除时挂起行不该被
-- 级联删掉（那段关系仍在对方的库里），而且挂起可能发生在任何 peers 行落库之前。
-- E4 有一条反向自检专门盯这件事。
--
-- ── 为什么不存正文，只存关系四要素 ──
-- 关系行的全部内容就是 (owner_id, friend_id, status, created_at)，没有正文、
-- 没有标题、没有可被反查的隐私字段。存下来不增加任何新的暴露面。
--
-- ── 7 天这个值（Go 侧常量 friendSuspensionTTL）的由来 ──
-- 账号复制是**分钟级**的（同一轮 syncPeer 里目录在好友之前），所以正常时序
-- 几分钟内必然自愈。留 7 天是为了覆盖「两端不同时在线」的最坏情况：
-- 法定长假 + 一台机器关机一周，回来之后第一轮同步就该把关系补上。
-- 再长就没有意义了 —— 一周都没出现的账号，在这套「拉模型 + 每分钟一轮」的
-- 设计里等同于「对方已经不要这个账号了」，把它标 dead 让人看见才是诚实的。
-- 🔴 到期**不删行**，只标 dead（E3 的 state CHECK 就是这两档）：
--    删了就没人知道「这里曾经丢过一条关系」，而 dead 计数是唯一能让运维
--    发现「这台机器上有人的好友关系一直没同步上」的入口。
--
-- 本文件在事务里执行（store.go 的 applyOne），不写 BEGIN/COMMIT。
-- 只新增、不改写 0001–0042；幂等（IF NOT EXISTS）；无 UPDATE 回填、无破坏性改列。
-- **本迁移不碰 admin_audit_action_check**：挂起/重放是后台自动行为，不写审计，
-- 因此没有新 action 要进白名单（也就没有 0018/0039/0041 那类「忘了同步 CHECK
-- 枚举 → 23514 → 接口 500」的历史事故风险）。

-- ── A. 表 ──
CREATE TABLE IF NOT EXISTS federation_friend_pending (
  -- 这条关系是从哪个对端拉来的。重放时要用它写回 friendships 的副本，
  -- 归属守卫（owner 的 home_node 必须等于它）也要靠它。
  peer_node       SMALLINT    NOT NULL,
  -- 关系原文的两端。不带外键：见文件头「为什么故意没有外键」。
  owner_id        BIGINT      NOT NULL,
  friend_id       BIGINT      NOT NULL,
  -- 关系原文的 status / created_at。重放时必须原样写回 ——
  -- 若重放时改写成 active，一条「对端已解除」的关系会被复活成好友。
  row_status      TEXT        NOT NULL CHECK (row_status IN ('active','dissolved')),
  row_created_at  TIMESTAMPTZ NOT NULL,
  -- 首次挂起时间：7 天判死的起点。刻意**不随重试刷新**，
  -- 否则一条每轮都在重试的坏行永远到不了期。
  first_seen_at   TIMESTAMPTZ NOT NULL DEFAULT now(),
  -- 最近一次尝试时间（挂起与重放都算）。只用来看「这条多久没被碰过」。
  last_try_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
  -- 尝试次数：挂起时 +1，重放失败时 +1。用于排查「到底试了多少轮」，
  -- 不参与判死（判死只看时间，见文件头 7 天那段）。
  attempts        INTEGER     NOT NULL DEFAULT 1 CHECK (attempts > 0),
  -- pending = 还在等；dead = 等够了，已可见地判定为孤儿。
  state           TEXT        NOT NULL DEFAULT 'pending' CHECK (state IN ('pending','dead')),
  -- 判死时间。与 state 的关系由 E3 的自检盯住（dead 必须有时间）。
  dead_at         TIMESTAMPTZ,
  -- 最后一次失败原因（23503 的 SQL 片段，Go 侧截断到 300 字符）。
  -- 不截断会把整段 pgx 错误（含 SQL 与参数）反复写进库。
  last_error      TEXT        NOT NULL DEFAULT '',
  -- 主键选 (peer_node, owner_id, friend_id) 而不是自增 id：
  -- 挂起的语义就是「这**一条**关系还没落库」，同一对关系重复挂起必须是
  -- 同一行（幂等由 ON CONFLICT 保证），否则重试计数会散成一堆行、
  -- dead 计数也会随轮次线性膨胀。
  PRIMARY KEY (peer_node, owner_id, friend_id),
  -- 自己跟自己做「好友」是坏行（UpsertRemoteFriendship 已在 Go 侧判掉，
  -- 这里再兜一层：挂起表不该成为绕过校验的旁路）。
  CONSTRAINT federation_friend_pending_pair_ck CHECK (
    owner_id > 0 AND friend_id > 0 AND owner_id <> friend_id),
  -- dead 必须有 dead_at，pending 必须没有：两条任一缺失都会让
  -- 「过期扫描」与「dead 计数」这两个读数对不上。
  CONSTRAINT federation_friend_pending_dead_ck CHECK (
    (state = 'pending' AND dead_at IS NULL) OR
    (state = 'dead'    AND dead_at IS NOT NULL))
);

-- ── B. 两条部分索引 ──
-- 1) 过期扫描：WHERE state='pending' AND first_seen_at < now() - 7d。
--    部分索引只覆盖 pending：dead 行一旦标好就再也不会被这条扫描碰到，
--    留在一个全表索引里只会让它随着历史越堆越慢。
CREATE INDEX IF NOT EXISTS federation_friend_pending_expire
  ON federation_friend_pending (first_seen_at) WHERE state = 'pending';

-- 2) 重放取候选：WHERE peer_node=$1 AND state IN ('pending','dead')
--    AND 两端账号都在 accounts 里。前两列走主键前缀，这条索引只为
--    「按 state 过滤后仍是小集合」服务 —— 表通常只有几十行，
--    但它是每分钟都要跑一次的查询，别指望表永远这么小。
CREATE INDEX IF NOT EXISTS federation_friend_pending_replay
  ON federation_friend_pending (peer_node, state, first_seen_at);

-- ── C. 自检：五件事都到位了才允许提交 ──
-- 与 0041 的 E 段同一个理由：applyOne 把整份文件塞进一次 Exec，
-- CREATE TABLE IF NOT EXISTS 在表已存在时**整段跳过**，
-- 于是「列少了 / 索引没了 / 约束写错」在主路径完全无感。
DO $$
DECLARE
  col   text;
  idx   text;
  cnt   bigint;
BEGIN
  -- E1. 11 列逐条断言。
  FOREACH col IN ARRAY ARRAY[
    'peer_node', 'owner_id', 'friend_id', 'row_status', 'row_created_at',
    'first_seen_at', 'last_try_at', 'attempts', 'state', 'dead_at', 'last_error'
  ] LOOP
    IF NOT EXISTS (
      SELECT 1 FROM information_schema.columns
       WHERE table_schema = current_schema()
         AND table_name = 'federation_friend_pending' AND column_name = col
    ) THEN
      RAISE EXCEPTION '0043: federation_friend_pending 缺少列 %（表已存在时 CREATE TABLE IF NOT EXISTS 会整段跳过）', col;
    END IF;
  END LOOP;

  -- E2. 两条索引。少了 replay 那条不会报错，只是每分钟一轮的查询退化成全表扫；
  --     少了 expire 那条，7 天判死会随历史行数线性变慢 —— 两种都不会红。
  FOREACH idx IN ARRAY ARRAY[
    'federation_friend_pending_expire', 'federation_friend_pending_replay'
  ] LOOP
    IF NOT EXISTS (
      SELECT 1 FROM pg_indexes
       WHERE schemaname = current_schema()
         AND tablename = 'federation_friend_pending' AND indexname = idx
    ) THEN
      RAISE EXCEPTION '0043: federation_friend_pending 缺少索引 %', idx;
    END IF;
  END LOOP;

  -- E3. 两条 CHECK 必须在。dead_ck 是「state 与 dead_at 不许打架」的唯一保证：
  --     少了它，标 dead 时忘写 dead_at 会让 dead 计数与「有过期时间」的判断分歧，
  --     而这两种读数往往在事故复盘时才被人同时看到。
  FOREACH idx IN ARRAY ARRAY[
    'federation_friend_pending_pair_ck', 'federation_friend_pending_dead_ck'
  ] LOOP
    IF NOT EXISTS (
      SELECT 1 FROM pg_constraint
       WHERE conrelid = 'federation_friend_pending'::regclass
         AND contype = 'c' AND conname = idx
    ) THEN
      RAISE EXCEPTION '0043: 缺少约束 %', idx;
    END IF;
  END LOOP;

  -- E4. 🔴 反向断言：这张表**不许**有任何指向 accounts 的外键。
  --     有人会出于「数据完整性」的好意加上它，而后果恰恰相反：
  --     表里存的正是还不存在的 id，加了外键就等于「在最需要写的时候写不进去」，
  --     表现是挂起本身也失败，于是一条关系被静默丢弃 —— 回到修复前的状态。
  SELECT count(*) INTO cnt
    FROM pg_constraint
   WHERE conrelid = 'federation_friend_pending'::regclass
     AND contype = 'f'
     AND confrelid = 'accounts'::regclass;
  IF cnt <> 0 THEN
    RAISE EXCEPTION '0043: federation_friend_pending 上有 % 条指向 accounts 的外键，必须删掉（表里存的就是还不存在的 id）', cnt;
  END IF;

  -- E5. state 的取值域必须恰好是 pending / dead。
  --     用 LIKE 匹配定义文本，宽松但足够：只可能误报（子串撞名），不可能漏报。
  IF NOT EXISTS (
    SELECT 1 FROM pg_constraint
     WHERE conrelid = 'federation_friend_pending'::regclass
       AND contype = 'c' AND conname = 'federation_friend_pending_state_check'
       AND pg_get_constraintdef(oid) LIKE '%pending%'
       AND pg_get_constraintdef(oid) LIKE '%dead%'
  ) THEN
    RAISE EXCEPTION '0043: state 的 CHECK 缺 pending/dead 之一（判死扫描会查不到任何行）';
  END IF;
END $$;

-- ══════════════════════════════════════════════════════════════════
-- D. 彻底回退用的 DROP 清单
--
-- 🔴 迁移不回滚，只回滚代码：把读路径切回「23503 直接中止」的版本
--    （v0.51.1 及更早），本表留着不读就是零影响 —— 那才是默认的回退方式。
--    注意回退后行为会退回「一条脏行卡死整轮好友同步」，这是已知代价。
--
-- 只有「必须把 0043 从库里彻底抹掉」时才执行：
--
--   DROP INDEX IF EXISTS federation_friend_pending_expire;
--   DROP INDEX IF EXISTS federation_friend_pending_replay;
--   DROP TABLE IF EXISTS federation_friend_pending;   -- 连带 PK 与两条 CHECK
-- ══════════════════════════════════════════════════════════════════
