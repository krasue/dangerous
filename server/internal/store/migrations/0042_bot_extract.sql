-- ═══════════════ 0042_bot_extract.sql · v0.52.0 ═══════════════
-- 抽取管线（从对话里自动沉淀记忆）：bot_extract_settings + 审计白名单 61 → 63 值。
--
-- ── 一句话 ──
-- 机器人成功回话之后，异步看一眼最近几轮对话，按**运营方自己写的提示词**把值得
-- 长期记住的东西落成 bot_learning_items（scope='user'、owner_user_id=对话用户、
-- source='extract'）。**默认关闭**：没配提示词就完全不跑。
--
-- ── 为什么提示词是列，不是常量 ──
-- v0.50.3 的产品裁决：程序不内置任何系统提示（机器人怎么说话由运营方负责，
-- 程序只管程序）。抽取提示词同理 —— 它决定「什么算值得记住的事」，
-- 是运营方的产品内容。程序只负责三件事：调度、调用、**严格解析它的输出**。
-- 因此本表存的是**密文**（运营方可能把内部口径写进去）：
--   AAD = extract:<bot_id>:prompt（crypto.ExtractAAD，与 persona: / learn: 分开）
--
-- ── 为什么 enabled 与 prompt_cipher 必须同时成立 ──
-- 「开着但没有提示词」是一个**半死状态**：程序每次回话都会读一次配置、
-- 判断一次，然后什么都不做；而管理端看到「已开启」会以为在工作。
-- 所以库层直接禁掉这个组合（bot_extract_prompt_ck），接口层在「清空提示词」时
-- 同时把 enabled 落成 false —— 两道闸，同一件事。
--
-- ── prompt_sha256 为什么要单独一列 ──
-- 「提示词改没改」是管理端最常问的一句话，而比较明文需要解密、比较密文
-- 又因为每次 Seal 的 nonce 不同而没有意义（同一段明文两次加密的字节不相等）。
-- 存 32 字节摘要即可：不解密就能判断「与上次是不是同一版」。
--
-- 🔴 这一列**不是**用来「查内容」的：摘要不可逆，也不该被用来做任何检索。
--
-- ── 成本和护栏（数字在应用层，注释在这里）──
-- min_chars      对话文本短于它就完全不抽（一句「在吗」不值得花一次调用）
-- max_per_turn   单次最多落几条（多出来的静默丢弃）
-- cooldown_sec   同一会话两次抽取的最小间隔（防连珠炮式消耗）
-- slot           用哪个模型槽位；NULL = 复用回话那个主槽
-- 应用层还有一条「单 bot 每日上限」，那是进程内计数，不落库（重启归零）。
--
-- 本文件在事务里执行（store.go 的 applyOne），不写 BEGIN/COMMIT。
-- 只新增、不改写 0001–0041；幂等（IF NOT EXISTS / DROP CONSTRAINT IF EXISTS + ADD）；
-- 无 UPDATE 回填、无破坏性改列（见 ROLLBACK.md 数据层约束）。
--
-- 历史事故警示（0016:1-10 / 0018:7-9 / 0039:42-51 / 0041 文件头）：
-- 新增 admin_audit.action 忘了同步 CHECK 枚举 → 23514 → 接口 500。
-- 因此本文件 D 段一次性把当前生效的 **61 值**（0041 的最终形态）逐字保留
-- + 2 个 extract 动作，整体重建为 **63 值**。
-- ⚠️ 不是 0018 的 36 值、不是 0038 的 54 值、也不是 0039 的 58 值。

-- ── A. bot_extract_settings（一个机器人一份）──
CREATE TABLE IF NOT EXISTS bot_extract_settings (
  -- 主键就是 bot（1:1）。随账号走：bot 被删，配置一起消失（与 bot_profiles 同款）。
  bot_id        BIGINT      PRIMARY KEY REFERENCES accounts(id) ON DELETE CASCADE,
  -- 🔴 默认关：这个功能会**产生模型费用**，必须由运营方显式打开。
  enabled       BOOLEAN     NOT NULL DEFAULT FALSE,
  -- 🔒 抽取提示词（密文，AAD = extract:<bot_id>:prompt）。NULL = 未配置。
  prompt_cipher BYTEA,
  -- 提示词摘要（32 字节）：不解密即可判断「改没改」。
  prompt_sha256 BYTEA,
  -- 提示词字符数（明文）。与 bot_personas.byte_size 同一判据：**长度不是内容**，
  -- 而「有没有配 / 配了多长」是管理端每次都要看的两件事。
  -- 明文存下来，读配置就不必解密（运行时只在真要调模型时才解）。
  prompt_chars  INTEGER     NOT NULL DEFAULT 0,
  -- 用哪个槽位跑抽取。NULL = 复用回话的主槽（最常见）。
  slot          SMALLINT    CHECK (slot IS NULL OR slot BETWEEN 1 AND 3),
  -- 对话文本短于 min_chars 就不抽（省费用）。20 字大约是「一句完整的话」。
  min_chars     INTEGER     NOT NULL DEFAULT 20,
  -- 单次最多落几条。3 是比较保守的值：一次对话里真正值得记的通常不超过 3 条，
  -- 给大了只会让模型把琐事也列出来。
  max_per_turn  INTEGER     NOT NULL DEFAULT 3,
  -- 同会话冷却（秒）。300 秒 = 5 分钟：能覆盖一段正常对话，又不会被刷。
  cooldown_sec  INTEGER     NOT NULL DEFAULT 300,
  -- 联邦三件套里本表只用这两个（配置不参与跨节点复制，但归属仍要记）。
  home_node     SMALLINT    NOT NULL DEFAULT 0,
  created_at    TIMESTAMPTZ NOT NULL DEFAULT now(),
  updated_at    TIMESTAMPTZ NOT NULL DEFAULT now(),

  CONSTRAINT bot_extract_min_chars_ck   CHECK (min_chars BETWEEN 1 AND 2000),
  CONSTRAINT bot_extract_max_turn_ck    CHECK (max_per_turn BETWEEN 1 AND 20),
  -- 提示词长度上限与 Go 侧的 MaxPromptChars 同值（8000）。两侧分叉的症状是
  -- 「管理端能保存、运行时截断」或反过来，都在真库上才暴露。
  CONSTRAINT bot_extract_prompt_chars_ck CHECK (prompt_chars BETWEEN 0 AND 8000),
  -- 0 = 不冷却（只在明确知道自己在干什么时才这么配），上限一天。
  CONSTRAINT bot_extract_cooldown_ck    CHECK (cooldown_sec BETWEEN 0 AND 86400),
  CONSTRAINT bot_extract_node_ck        CHECK (home_node BETWEEN 0 AND 1023),
  -- sha256 必须是 32 字节（长度错了说明写路径把 hex 串塞进了 BYTEA，
  -- 那种值永远无法用来判「改没改」）。
  CONSTRAINT bot_extract_sha_len_ck
    CHECK (prompt_sha256 IS NULL OR octet_length(prompt_sha256) = 32),
  -- 🔴 「开着但没有提示词」必须在库层就写不进去（见文件头）。
  CONSTRAINT bot_extract_prompt_ck
    CHECK ((NOT enabled) OR prompt_cipher IS NOT NULL)
);

-- ── B. D. 整体重建 admin_audit_action_check（61 既有 + 2 新增 = 63 值）──
-- 既有 61 值逐字保留（0041_bot_learning.sql 的 D 段原文），一个都不能漏。
-- 本次新增 2 个值：
--   bot_extract_update   改配置（含首次配置提示词）
--   bot_extract_disable  关掉抽取（独立动作：它是「停止花钱」这件事的留痕）
ALTER TABLE admin_audit DROP CONSTRAINT IF EXISTS admin_audit_action_check;
ALTER TABLE admin_audit ADD CONSTRAINT admin_audit_action_check
  CHECK (action IN (
    'approve','reject','disable','enable','set_role',
    'soft_delete','restore','hard_delete',
    'mute','unmute',
    'term_create','term_update','term_enable','term_disable','term_delete','term_import_preset',
    'message_view','image_view',
    'room_dissolve','room_member_remove','room_transfer',
    'reset_password','room_role_admin','room_role_member',
    'bot_create','bot_update','bot_delete',
    'bot_enable','bot_disable',
    'bot_slot_upsert','bot_slot_delete','bot_slot_clear_key',
    'bot_primary_switch','bot_global_toggle','bot_direct_toggle','bot_test_connection',
    'site_filing_update',
    'node_add','node_update','node_remove','node_revoke',
    'manifest_publish','manifest_reject',
    'federation_peer_add','federation_peer_remove',
    'federation_force_sync','federation_replay_event',
    'ticket_revoke','node_drain',
    'node_demote_admins','message_backfill',
    'article_takedown','article_restore',
    'version_announce',
    'bot_persona_import','bot_persona_activate','bot_persona_delete','bot_persona_export',
    'bot_learning_add','bot_learning_delete','bot_learning_import',
    -- v0.52.0
    'bot_extract_update','bot_extract_disable'
  ));

-- ── C. 自检：四件事都到位了才允许提交 ──────────────────────────
-- 本机没有 PostgreSQL，这些断言未经真库执行（真库验证放在 n0 / 测试库上做）。
-- 它们的价值不在「防御未来的错误」，而在「确认上面几段真的执行了」：
-- applyOne 把整份文件塞进一次 Exec，中间某段被误删时不会有人报错。
DO $$
DECLARE
  col    text;
  act    text;
  total  bigint;
  vals   bigint;
BEGIN
  -- C1. 9 列逐条断言（CREATE TABLE IF NOT EXISTS 在表已存在时整段跳过，
  --     于是「列少了」在主路径完全无感 —— 迁移报绿，直到第一次读配置才 42703）。
  FOREACH col IN ARRAY ARRAY[
    'bot_id', 'enabled', 'prompt_cipher', 'prompt_sha256', 'prompt_chars', 'slot',
    'min_chars', 'max_per_turn', 'cooldown_sec', 'home_node',
    'created_at', 'updated_at'
  ] LOOP
    IF NOT EXISTS (
      SELECT 1 FROM information_schema.columns
       WHERE table_schema = current_schema()
         AND table_name = 'bot_extract_settings' AND column_name = col
    ) THEN
      RAISE EXCEPTION '0042: bot_extract_settings 缺少列 %', col;
    END IF;
  END LOOP;

  -- C2. 「开着必须有提示词」的约束必须在（半死状态的唯一库层防线）。
  IF NOT EXISTS (
    SELECT 1 FROM pg_constraint
     WHERE conrelid = 'bot_extract_settings'::regclass AND contype = 'c'
       AND conname = 'bot_extract_prompt_ck'
  ) THEN
    RAISE EXCEPTION '0042: 缺少 bot_extract_prompt_ck（enabled 为真时必须已配提示词）';
  END IF;

  -- C3. 白名单：全局只有一条同名约束。
  SELECT count(*) INTO total FROM pg_constraint WHERE conname = 'admin_audit_action_check';
  IF total <> 1 THEN
    RAISE EXCEPTION '0042: admin_audit_action_check 约束数 = %，期望恰好 1', total;
  END IF;

  -- C4. 值数必须是 63：这条数是本版最容易错的地方（照旧基线重建会静默删动作）。
  --     真库上再数一遍由 *_pg_test.go 负责；这里先挡一次「文件少抄了一个」。
  SELECT count(*) INTO vals
    FROM pg_constraint c,
         LATERAL regexp_matches(pg_get_constraintdef(c.oid), '''([a-z_]+)''', 'g') AS m
   WHERE c.conrelid = 'admin_audit'::regclass
     AND c.conname = 'admin_audit_action_check';
  IF vals <> 63 THEN
    RAISE EXCEPTION '0042: admin_audit.action 白名单值数 = %，期望 63', vals;
  END IF;

  -- C5. 2 个新动作必须在白名单里（写审计时会 23514 → 500）。
  FOREACH act IN ARRAY ARRAY['bot_extract_update', 'bot_extract_disable'] LOOP
    IF NOT EXISTS (
      SELECT 1 FROM pg_constraint
       WHERE conrelid = 'admin_audit'::regclass
         AND conname = 'admin_audit_action_check'
         AND pg_get_constraintdef(oid) LIKE '%' || act || '%'
    ) THEN
      RAISE EXCEPTION '0042: admin_audit.action 白名单缺少 %', act;
    END IF;
  END LOOP;

  -- C6. 反向断言：抽查最容易在「照抄旧基线」时丢失的既有动作。
  FOREACH act IN ARRAY ARRAY[
    'bot_learning_add', 'bot_learning_import', 'bot_learning_delete',
    'bot_persona_import', 'version_announce', 'article_restore',
    'node_demote_admins', 'site_filing_update'
  ] LOOP
    IF NOT EXISTS (
      SELECT 1 FROM pg_constraint
       WHERE conrelid = 'admin_audit'::regclass
         AND conname = 'admin_audit_action_check'
         AND pg_get_constraintdef(oid) LIKE '%' || act || '%'
    ) THEN
      RAISE EXCEPTION '0042: admin_audit.action 白名单丢失既有动作 %（23514 → 接口 500）', act;
    END IF;
  END LOOP;
END $$;

-- ══════════════════════════════════════════════════════════════════
-- D. 彻底回退用的 DROP 清单
--
-- 🔴 迁移不回滚，只回滚代码：把抽取管线停掉（Service 里不注入 extract store）
-- 就是零影响 —— enabled 默认 false，没有配置行时一行代码路径都不进。
--
-- 只有在「必须把 0042 从库里彻底抹掉」时才执行下面这些：
-- 先删表，再把白名单退回 61 值（0041 原文）。白名单那一步无法用 IF EXISTS
-- 表达：DROP 之后必须立刻 ADD 回 61 值，中间任何空窗都会让 InsertAudit 23514。
--
--   DROP TABLE IF EXISTS bot_extract_settings;
--
--   ALTER TABLE admin_audit DROP CONSTRAINT IF EXISTS admin_audit_action_check;
--   ALTER TABLE admin_audit ADD CONSTRAINT admin_audit_action_check CHECK (action IN (
--     'approve','reject','disable','enable','set_role',
--     'soft_delete','restore','hard_delete',
--     'mute','unmute',
--     'term_create','term_update','term_enable','term_disable','term_delete','term_import_preset',
--     'message_view','image_view',
--     'room_dissolve','room_member_remove','room_transfer',
--     'reset_password','room_role_admin','room_role_member',
--     'bot_create','bot_update','bot_delete',
--     'bot_enable','bot_disable',
--     'bot_slot_upsert','bot_slot_delete','bot_slot_clear_key',
--     'bot_primary_switch','bot_global_toggle','bot_direct_toggle','bot_test_connection',
--     'site_filing_update',
--     'node_add','node_update','node_remove','node_revoke',
--     'manifest_publish','manifest_reject',
--     'federation_peer_add','federation_peer_remove',
--     'federation_force_sync','federation_replay_event',
--     'ticket_revoke','node_drain',
--     'node_demote_admins','message_backfill',
--     'article_takedown','article_restore',
--     'version_announce',
--     'bot_persona_import','bot_persona_activate','bot_persona_delete','bot_persona_export',
--     'bot_learning_add','bot_learning_delete','bot_learning_import'
--   ));
-- ══════════════════════════════════════════════════════════════════
