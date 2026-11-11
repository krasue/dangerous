-- ═══════════════ 0037_av.sql · v0.39.0 ═══════════════
-- 语音消息（kind='voice' + duration_ms）与通话事件表（call_sessions）。
--
-- 本迁移解决三个「看起来能插、实际插不进去」的问题，顺序不能乱：
--   ① 0004 把 kind 的取值写死在 ('text','image','system')；
--   ② 0004 还有一条**匿名**表级约束，把 blob_id 绑死在 image 上；
--   ③ 气泡宽度要按秒数映射，时长必须是明文列，不能塞进密文。
-- ①②任意一条没改，每一条语音消息都会 23514 失败并让整个迁移事务回滚。
--
-- 🔴 关于 ② 的坑（团队复核过的真实风险）：
--    Postgres 给匿名 CHECK 自动命名（messages_check / messages_check1 / …），
--    名字取决于**约束出现的先后**，不是语义。照抄一个猜出来的名字 + IF EXISTS
--    的后果是「DROP 静默没命中、ADD 照样成功」—— 迁移显示成功，旧约束还在拦，
--    表现为语音消息永远 23514，且从日志里完全看不出原因。
--
--    因此这里不赌名字，做了两层：
--      a) 先按真库实测名 messages_check1 删一次（n1 healthy 库 2026-11-12 实测）；
--      b) 再扫一遍 pg_constraint，凡「定义里出现 blob_id 却还没认 voice」的
--         CHECK 一律按**实际查到的 conname** 删掉。
--    最后还有一段自检：如果删完仍存在这种约束，直接 RAISE EXCEPTION 让迁移失败。
--    宁可迁移报错，也不要留下一条静默的 23514。
--
-- 单事务由 store.applyOne 负责，本文件不写 BEGIN/COMMIT。

-- ── A. messages 放行 kind='voice' ───────────────────────────────

ALTER TABLE messages DROP CONSTRAINT IF EXISTS messages_kind_check;
ALTER TABLE messages ADD  CONSTRAINT messages_kind_check
  CHECK (kind IN ('text','image','voice','system'));

-- ── B. blob_id 约束：语音消息同样需要 blob_id ────────────────────

-- b1) 真库实测名（见文件头）。名字对不上也无所谓，下面 b2 会兜住。
ALTER TABLE messages DROP CONSTRAINT IF EXISTS messages_check1;

-- b2) 兜底：按**定义内容**而不是名字查找残留的「blob 只能是图片」约束。
--     正则/字符串匹配的边界要卡死：只认同时含 blob_id 且不含 voice 的 CHECK，
--     避免误伤 conversation_type / duration_ms 那几条。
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
  CHECK ( (kind IN ('image','voice') AND blob_id IS NOT NULL)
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

  IF NOT EXISTS (
    SELECT 1 FROM information_schema.columns
     WHERE table_schema = current_schema()
       AND table_name = 'messages' AND column_name = 'duration_ms'
  ) THEN
    RAISE EXCEPTION '0037: messages.duration_ms 未建立';
  END IF;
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
  media       TEXT        NOT NULL,
  result      TEXT        NOT NULL,
  reason      TEXT        NOT NULL DEFAULT '',
  started_at  TIMESTAMPTZ NOT NULL,          -- invite 送达（振铃开始）
  ended_at    TIMESTAMPTZ NOT NULL,
  duration_ms INT         NOT NULL DEFAULT 0,
  relay_used  BOOLEAN     NOT NULL DEFAULT false,
  -- 写入本行的节点号。纯排查用，**绝不参与路由/授权/推送判定**。
  recorded_by_node SMALLINT NOT NULL DEFAULT 0,
  created_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
  CONSTRAINT call_sessions_media_check  CHECK (media  IN ('voice','video')),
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
    CHECK (duration_ms >= 0 AND (duration_ms = 0 OR result IN ('ended','failed')))
);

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
