-- ═══════════════ 0037_av.sql · v0.39.0 ═══════════════
-- 语音消息（kind='voice' + duration_ms）与通话事件表（call_sessions）。
--
-- 本迁移解决三个「看起来能插、实际插不进去」的问题，顺序不能乱：
--   ① 0004 把 kind 的取值写死在 ('text','image','system')；
--   ② 0004 还有一条**匿名**表级约束，把 blob_id 绑死在 image 上；
--   ③ 气泡宽度要按秒数映射，时长必须是明文列，不能塞进密文。
-- ①②任意一条没改，每一条语音消息都会 23514 失败并让整个迁移事务回滚。
--
-- 🔴🔴 本迁移额外修了一个**长期存在的老 bug**（回溯发现，与语音无关）：
--
--    0004 的 ② 那条约束写的是「kind='image' ⇒ blob_id IS NOT NULL」，
--    0013 加 recalled_at（撤回）时只加了一列，**没动这条约束**。
--    而撤回的实现（store.RecallMessage）必然 `SET blob_id = NULL, recalled_at = now()`。
--    于是：**图片消息的撤回从 0013（撤回上线）那天起就一直是 500，从来没有成功过一次。**
--    （同一账号、同一时间窗内的 text 撤回是 200，所以这个 bug 在人工点测里
--    很容易被「撤回是好的啊」带过去 —— 只有拿图片去撤才会撞上。）
--
--    修法只能在这里做（已发布迁移不允许改写），而且必须把「未撤回的 image/voice
--    仍然必须有 blob_id」这条不变量保住：
--      - image/voice 且**未撤回** → blob_id 必须非空（原不变量，不放宽）
--      - image/voice 且**已撤回** → blob_id 允许为 NULL（新增的唯一放宽点）
--      - 非 image/voice       → blob_id 必须为 NULL（原不变量，不放宽）
--    放宽点只有「已撤回」这一态，且这一态由服务端写路径唯一产生，
--    因此不构成「可以随便塞一条没有 blob 的图片消息」的口子。
--
-- 🔴 关于 ② 的坑（团队复核过的真实风险）：
--    Postgres 给匿名 CHECK 自动命名（messages_check / messages_check1 / …），
--    名字取决于**约束出现的先后**，不是语义。照抄一个猜出来的名字 + IF EXISTS
--    的后果是「DROP 静默没命中、ADD 照样成功」—— 迁移显示成功，旧约束还在拦，
--    表现为语音消息永远 23514，且从日志里完全看不出原因。
--
--    因此这里**只按定义内容删**（扫 pg_constraint，凡「定义里出现 blob_id 却
--    还没认 voice」的 CHECK 一律按实际查到的 conname 删掉）。
--    早期版本曾额外有一条「按真库实测名 messages_check1 删一次」的快路径，
--    已删除：QA 构造「匿名约束名字对调」的环境后证明它会**无条件删掉一条
--    与本迁移无关的会话完整性约束**（direct ⇒ peer_id NOT NULL AND room_id NULL），
--    而且 EXIT=0、没有 NOTICE。按名删省下的那一次全表扫描，代价是可能删掉
--    一条数据完整性不变量 —— 不划算。
--
--    最后还有一段自检：如果删完仍存在这种约束，直接 RAISE EXCEPTION 让迁移失败。
--    宁可迁移报错，也不要留下一条静默的 23514。
--
-- 单事务由 store.applyOne 负责，本文件不写 BEGIN/COMMIT。

-- ── A. messages 放行 kind='voice' ───────────────────────────────

ALTER TABLE messages DROP CONSTRAINT IF EXISTS messages_kind_check;
ALTER TABLE messages ADD  CONSTRAINT messages_kind_check
  CHECK (kind IN ('text','image','voice','system'));

-- ── B. blob_id 约束：语音消息同样需要 blob_id，撤回态允许它为空 ──

-- 按**定义内容**而不是名字查找残留的「blob 只能是图片」约束。
-- 正则/字符串匹配的边界要卡死：只认同时含 blob_id 且不含 voice 的 CHECK，
-- 避免误伤 conversation_type / duration_ms 那几条。
-- 注意 NOT LIKE '%voice%' 同时把本文件下面新建的那条排除在外（它含 voice），
-- 所以重跑本迁移时不会自己删自己。
DO $$
DECLARE
  c record;
BEGIN
  FOR c IN
    SELECT conname
      FROM pg_constraint
     WHERE conrelid = 'messages'::regclass
       AND contype  = 'c'
       AND pg_get_constraintdef(oid) LIKE '%blob_id%'
       AND pg_get_constraintdef(oid) NOT LIKE '%voice%'
  LOOP
    EXECUTE format('ALTER TABLE messages DROP CONSTRAINT %I', c.conname);
    RAISE NOTICE '0037: 已删除旧的 blob_id 约束 %', c.conname;
  END LOOP;
END $$;

-- 幂等：重跑本文件时先把上次建的同名约束摘掉，避免 duplicate_object。
ALTER TABLE messages DROP CONSTRAINT IF EXISTS messages_blob_kind_check;
ALTER TABLE messages ADD  CONSTRAINT messages_blob_kind_check
  CHECK ( (kind IN ('image','voice') AND (blob_id IS NOT NULL OR recalled_at IS NOT NULL))
       OR (kind NOT IN ('image','voice') AND blob_id IS NULL) );

-- ── C. 明文时长列 ────────────────────────────────────────────────
-- 时长决定气泡宽度（1″ 和 60″ 的宽度差 3 倍），渲染必须读得到，
-- 所以它是**明文**列而不是密文的一部分。它是元数据，不含任何内容：
-- 知道「这条 12 秒」推不出「说了什么」，与 hit_count 同类。

ALTER TABLE messages ADD COLUMN IF NOT EXISTS duration_ms INT;

ALTER TABLE messages DROP CONSTRAINT IF EXISTS messages_duration_ms_check;
ALTER TABLE messages ADD  CONSTRAINT messages_duration_ms_check
  CHECK ( (kind = 'voice' AND duration_ms IS NOT NULL
           AND duration_ms BETWEEN 1 AND 60000)
       OR (kind <> 'voice' AND duration_ms IS NULL) );

-- ── D. 自检：三层都到位了才允许提交 ──────────────────────────────
-- 只做「加上了」的检查是不够的 —— 真正致命的是「旧的还在」。
DO $$
BEGIN
  IF NOT EXISTS (
    SELECT 1 FROM pg_constraint
     WHERE conrelid = 'messages'::regclass AND contype = 'c'
       AND conname = 'messages_kind_check'
       AND pg_get_constraintdef(oid) LIKE '%voice%'
  ) THEN
    RAISE EXCEPTION '0037: messages_kind_check 未放行 voice';
  END IF;

  IF EXISTS (
    SELECT 1 FROM pg_constraint
     WHERE conrelid = 'messages'::regclass AND contype = 'c'
       AND pg_get_constraintdef(oid) LIKE '%blob_id%'
       AND pg_get_constraintdef(oid) NOT LIKE '%voice%'
  ) THEN
    RAISE EXCEPTION '0037: 仍存在把 blob_id 绑死在 image 上的旧约束（名字见上一条 NOTICE）';
  END IF;

  IF NOT EXISTS (
    SELECT 1 FROM pg_constraint
     WHERE conrelid = 'messages'::regclass AND contype = 'c'
       AND conname = 'messages_blob_kind_check'
  ) THEN
    RAISE EXCEPTION '0037: messages_blob_kind_check 未建立';
  END IF;

  -- 🔴 撤回态必须被放行。缺了 recalled_at 这一条的后果不是「语音发不出去」，
  -- 而是**撤回永远 500**，而那条路径要真的撤回一条图片/语音才走到 ——
  -- 与 media_type 写错 'voice' 完全同一类：平时一切正常，一按撤回就炸。
  IF NOT EXISTS (
    SELECT 1 FROM pg_constraint
     WHERE conrelid = 'messages'::regclass AND contype = 'c'
       AND conname = 'messages_blob_kind_check'
       AND pg_get_constraintdef(oid) LIKE '%recalled_at%'
  ) THEN
    RAISE EXCEPTION '0037: messages_blob_kind_check 没有放行 recalled_at（撤回会 500）';
  END IF;

  IF NOT EXISTS (
    SELECT 1 FROM information_schema.columns
     WHERE table_schema = current_schema()
       AND table_name = 'messages' AND column_name = 'duration_ms'
  ) THEN
    RAISE EXCEPTION '0037: messages.duration_ms 未建立';
  END IF;

  -- 🔴 这一条是补的：原来只查了「duration_ms **列**在不在」，没查「那条**约束**
  -- 在不在」。QA 逐条拆掉自检覆盖的四件事时发现，删掉这条 ADD 之后整个迁移
  -- 仍然 EXIT=0 静默通过，随后 duration_ms=60001 可以正常插入。
  -- 文件头承诺的是「三层都到位才允许提交」，那四项就都得逐项断言。
  IF NOT EXISTS (
    SELECT 1 FROM pg_constraint
     WHERE conrelid = 'messages'::regclass AND contype = 'c'
       AND conname = 'messages_duration_ms_check'
  ) THEN
    RAISE EXCEPTION '0037: messages_duration_ms_check 未建立';
  END IF;

  -- 顺带钉死一件与「按名删」有关的事：本迁移**不许**再出现按匿名约束实测名
  -- 直接 DROP 的语句。QA 把 messages_check 与 messages_check1 的名字对调之后，
  -- 那种语句会无条件删掉一条与本迁移无关的会话完整性约束，且全程无 NOTICE。
END $$;

-- ── E. 通话事件表（最小字段，不含 IP / 媒体 / 任何可还原内容）─────
--
-- 只在**终结时**写一行（见架构 §2.4）。因此不存在「未完成的僵尸行」，
-- 也就不需要「重启后修复未完成呼叫」这类逻辑 —— 那些行从来就不该存在。
--
-- 🔴 本表**不参与联邦复制**（故意不给 home_node / fed_seq / origin_node 三件套）：
--    它是按节点本地的事件副本，一通跨节点通话会在两个节点各写自己的一行。
--    加进复制会 PK 冲突，也会让「谁在什么时候打过给谁」在同一网络里多存好几份。
--
-- 🔴 列名是 recorded_by_node 而不是 home_node：本项目的 home_node 专指
--    「账号归属节点」，混用会诱导后一个人拿它去做路由/授权判断。这里只是排查用。

CREATE TABLE IF NOT EXISTS call_sessions (
  call_id     TEXT PRIMARY KEY,
  caller_id   BIGINT      NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
  callee_id   BIGINT      NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
  -- 🔴 列名是 media_type、取值是 'audio' | 'video'，与 invite.media_type
  --    **同名同值**（架构 §8 命名表）。这里出现过一次真实事故：初版把列写成
  --    media、值写成 'voice'，而 wire 上发的是 'audio' —— 两者对不上时，
  --    「迁移成功、接口 201、只在真的挂断那一刻 23514」，也就是通话记录
  --    永远写不进去而通话本身看起来完全正常。
  --    'voice' 这个词在本项目里**只属于 messages.kind**，不许出现在媒体类型上。
  media_type  TEXT        NOT NULL,
  result      TEXT        NOT NULL,
  reason      TEXT        NOT NULL DEFAULT '',
  started_at  TIMESTAMPTZ NOT NULL,          -- invite 送达（振铃开始）
  ended_at    TIMESTAMPTZ NOT NULL,
  duration_ms INT         NOT NULL DEFAULT 0,
  relay_used  BOOLEAN     NOT NULL DEFAULT false,
  -- 中继字节数（Q8「必须记录用量」的落点）。客户端 getStats() 的本端视角：
  -- in = 收到，out = 发出。服务端不换算、不猜对端，拿不到就写 0。
  relay_bytes_in  BIGINT  NOT NULL DEFAULT 0,
  relay_bytes_out BIGINT  NOT NULL DEFAULT 0,
  -- 写入本行的节点号。纯排查用，**绝不参与路由/授权/推送判定**。
  recorded_by_node SMALLINT NOT NULL DEFAULT 0,
  created_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
  CONSTRAINT call_sessions_media_check  CHECK (media_type IN ('audio','video')),
  CONSTRAINT call_sessions_result_check CHECK (result IN
    ('ended','missed','rejected','failed','busy','canceled')),
  -- 树莓派没有 RTC，客户端时钟不可信；一条 ended_at < started_at 的行会让
  -- 「最近通话」排序错乱，所以在库层挡掉。
  CONSTRAINT call_sessions_span_check   CHECK (ended_at >= started_at),
  CONSTRAINT call_sessions_self_check   CHECK (caller_id <> callee_id),
  CONSTRAINT call_sessions_node_check   CHECK (recorded_by_node BETWEEN 0 AND 1023),
  -- 只有真通过电话的两种终态才允许带时长：
  --   ended  正常挂断、failed 通话中网络中断（T17）。
  -- missed / rejected / busy / canceled 一定是零时长 —— 这条约束挡的是
  -- 「客户端上报了错字段」这类脏数据，它不会在测试里出现，只会在半年后出现。
  CONSTRAINT call_sessions_duration_check
    CHECK (duration_ms >= 0 AND (duration_ms = 0 OR result IN ('ended','failed'))),
  -- 没走中继却有字节数 = 客户端上报串了字段。这类脏数据不会在测试里出现，
  -- 只会在半年后的某次账单核对时出现。
  CONSTRAINT call_sessions_relay_bytes_check
    CHECK (relay_bytes_in >= 0 AND relay_bytes_out >= 0
           AND (relay_used OR (relay_bytes_in = 0 AND relay_bytes_out = 0)))
);

-- ── E1. 列存在性自检（**必须在 E2 之前**）──────────────────────────
--
-- 🔴 这一段的位置是有语义的，别顺手把它挪到文件末尾去「和 F 放一起」。
--
-- 下面 E2 里的 2 条 ADD CONSTRAINT 与 4 条 CREATE INDEX 一共引用 8 个列
-- （media_type / relay_bytes_in / relay_bytes_out / relay_used /
--  caller_id / callee_id / started_at / created_at）。**E1 放在末尾**时，
-- E2 会先裸炸一个 42703，这里精心写的「缺哪一列」点名永远不会被执行到 ——
-- 排障从「照着异常信息改」退回「猜是哪一列」。
--
-- 这不是推演，是 QA 在隔离 PG 集群上实测出来的（**E1 上移之前**）：
--   DROP COLUMN reason / duration_ms / recorded_by_node → P0001 当场点名 ✅
--   DROP COLUMN relay_bytes_in / media_type / created_at → 裸 42703 ❌
-- 前三列不被 E2 引用，后三列被引用 —— 差别只在这一点上，与「断言写没写」无关。
--
-- 🔴 第二个理由（QA 把 E1 整段挪回末尾做变异实测出来的，比第一个更大）：
--   E1 放在末尾时，`duration_ms` / `recorded_by_node` 这两列**不会**裸炸 42703 ——
--   它们会被 **F 段**先抓到，报的是
--     「0037: call_sessions 缺少约束 call_sessions_duration_check」
--     「0037: call_sessions 缺少约束 call_sessions_node_check」
--   也就是把「列被删了」误诊成「约束丢了」。
--
--   为什么会被误诊：`DROP COLUMN ... CASCADE` 会连带删掉引用该列的 CHECK 约束。
--   于是 F 段的观察是对的（该约束确实不在），定性是错的（不是「约束丢了」，
--   是「列没了 → 约束建不起来 → 约束也不在」），而报错文案「缺少约束 %」
--   把这个错误定性直接说出口了。排障的人会去 ALTER TABLE ADD CONSTRAINT，
--   然后撞上 42703，再花一轮才明白问题在列上。
--
--   这是纪律 H 的教科书案例：**观察对、定性错**。比第一个理由更值得防 ——
--   裸炸 42703 至少老实，指错方向的 42703 才是真的贵。
--   所以 E1 前移同时守住两件事：E2 引用的 8 列裸炸、F 段的 2 类误诊。
--
-- 反过来，F 段（约束存在性断言）必须在 E2 **之后**：E2 的职责就是把约束
-- 补回来，提前断言等于在「本来会被修好」的状态上报错。
DO $$
DECLARE
  col   text;
BEGIN
  IF NOT EXISTS (
    SELECT 1 FROM information_schema.columns
     WHERE table_schema = current_schema()
       AND table_name = 'call_sessions' AND column_name = 'media_type'
  ) THEN
    RAISE EXCEPTION '0037: call_sessions.media_type 列不存在（是不是写成了 media？）';
  END IF;

  -- 🔴 14 列逐条断言，不只断言那一列「特别重要」的。
  --
  -- 为什么必须列全量：`CREATE TABLE IF NOT EXISTS` 在表已存在时**整段跳过**，
  -- 于是「列少了」这件事在主路径完全无感 —— 迁移报绿、接口 201、通话能打通，
  -- 只有**终结落库**那一刻 42P01/42703，而那条路径是最少被手动走到的。
  -- QA 的 R7 实验就是 `ALTER TABLE call_sessions DROP COLUMN reason` 之后重跑迁移：
  -- 迁移绿、写库炸。缺哪一列，异常信息必须点名哪一列 —— 否则排障从「看代码」
  -- 变成「猜哪一列」。
  FOREACH col IN ARRAY ARRAY[
    'call_id', 'caller_id', 'callee_id', 'media_type', 'result', 'reason',
    'started_at', 'ended_at', 'duration_ms', 'relay_used',
    'relay_bytes_in', 'relay_bytes_out', 'recorded_by_node', 'created_at'
  ] LOOP
    IF NOT EXISTS (
      SELECT 1 FROM information_schema.columns
       WHERE table_schema = current_schema()
         AND table_name = 'call_sessions' AND column_name = col
    ) THEN
      RAISE EXCEPTION '0037: call_sessions 缺少列 %（表已存在时 CREATE TABLE IF NOT EXISTS 会整段跳过，所以这类缺失只在「终结落库」那一刻炸）', col;
    END IF;
  END LOOP;
END $$;

-- ── E2. 约束归一化（**必须在 CREATE TABLE 之外再做一遍**）────────
--
-- 🔴 `CREATE TABLE IF NOT EXISTS` 在「表已经存在」时**什么也不做** ——
-- 包括它内部写的那六条 CHECK。于是有一个只在真实运维里才会出现的坏状态：
-- 表被建出来之后，任何人（或本迁移的早期版本）drop 掉其中一条约束，
-- 重跑迁移都显示成功，而那条检查从此永远不存在，脏数据随便进。
--
-- 这不是假设：本迁移的初版把 media_type 写成了 ('voice','video')，
-- 修好之后重跑时才发现「表已存在」把新定义整个跳过了 —— 也就是
-- 「迁移成功、约束还是错的」。所以这两条**故意**用 DROP + ADD 重写。
ALTER TABLE call_sessions DROP CONSTRAINT IF EXISTS call_sessions_media_check;
ALTER TABLE call_sessions ADD  CONSTRAINT call_sessions_media_check
  CHECK (media_type IN ('audio','video'));

ALTER TABLE call_sessions DROP CONSTRAINT IF EXISTS call_sessions_relay_bytes_check;
ALTER TABLE call_sessions ADD  CONSTRAINT call_sessions_relay_bytes_check
  CHECK (relay_bytes_in >= 0 AND relay_bytes_out >= 0
         AND (relay_used OR (relay_bytes_in = 0 AND relay_bytes_out = 0)));

-- 派生提示条（§2.7）按 peer 反查「我参与的通话」。
CREATE INDEX IF NOT EXISTS call_sessions_caller_idx
  ON call_sessions (caller_id, started_at DESC);
CREATE INDEX IF NOT EXISTS call_sessions_callee_idx
  ON call_sessions (callee_id, started_at DESC);
-- 中继用量聚合（D2 的管理侧只读查询）走这条部分索引。
CREATE INDEX IF NOT EXISTS call_sessions_relay_idx
  ON call_sessions (started_at) WHERE relay_used;
-- 30 天 TTL 清理的扫描键。
CREATE INDEX IF NOT EXISTS call_sessions_created_idx
  ON call_sessions (created_at);

-- ── F. E2 的**事后校验**：约束补回来了吗、媒体类型的值对不对 ────────
--
-- ⚠️ 这一段**正常永远红不了** —— 它不是「防御未来的错误」，它是「确认 E2
-- 真的执行了」。F 检查的是七条 CHECK 是否都在（其中 media_check 与
-- relay_bytes_check 正是 E2 用 DROP + ADD 重写的那两条），外加 media_check
-- 的定义里有没有混进 'voice'。换句话说：F 红 = E2 没生效，而不是
-- 「有人写错了 SQL」。
--
-- 为什么这条也要留：'voice' 这个错值不会让任何东西立刻报错 ——
-- 建表成功、接口 201、通话能打通，只有**终结落库**那一刻 23514，
-- 而那条路径是最少被手动走到的（要真挂断一次）。本迁移的初版就踩过它。
--
-- 🔴 列存在性断言**不在这里**（见 E1）：E1 必须在 E2 之前跑，否则 E2 会先
-- 裸炸 42703，这里的点名永远轮不到。两个断言的先后顺序是它们各自有效的前提。
DO $$
DECLARE
  cname text;
BEGIN
  IF EXISTS (
    SELECT 1 FROM pg_constraint
     WHERE conrelid = 'call_sessions'::regclass AND contype = 'c'
       AND conname = 'call_sessions_media_check'
       AND pg_get_constraintdef(oid) LIKE '%voice%'
  ) THEN
    RAISE EXCEPTION '0037: call_sessions.media_type 的 CHECK 里出现了 voice（应为 audio|video）';
  END IF;

  FOREACH cname IN ARRAY ARRAY[
    'call_sessions_media_check',
    'call_sessions_result_check',
    'call_sessions_span_check',
    'call_sessions_self_check',
    'call_sessions_node_check',
    'call_sessions_duration_check',
    'call_sessions_relay_bytes_check'
  ] LOOP
    IF NOT EXISTS (
      SELECT 1 FROM pg_constraint
       WHERE conrelid = 'call_sessions'::regclass AND contype = 'c' AND conname = cname
    ) THEN
      RAISE EXCEPTION '0037: call_sessions 缺少约束 %', cname;
    END IF;
  END LOOP;
END $$;
