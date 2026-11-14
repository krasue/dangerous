-- ═══════════════ 0041_bot_learning.sql · v0.51.0 ═══════════════
-- 学习条目（知识 + 记忆合并成一张表）：bot_learning_items + 3 条索引
-- + 审计白名单 58 → 61 值。
--
-- ── 一句话 ──
-- 管理员 / Agent 通过 CLI 把「知识」（FAQ、政策、设定）与「记忆」（某个人的事实）
-- 灌进来，机器人回话时按当前消息检索命中项、拼进 system。**存储、检索、注入
-- 共用一套**：一条 item 就是一行，靠 scope / kind 区分它是知识还是记忆。
--
-- ── 为什么是一张表而不是两张 ──
-- 知识与记忆的**形状完全相同**（一段正文 + 归属 + 来源 + 置信度），唯一的差别是
-- 「谁能看到」：知识是 bot 级（人人可见），记忆是 user 级（只对某个人可见）。
-- 拆两张表的代价是两套 CRUD、两套去重、两套检索、两套后台接口 —— 而它们的
-- 检索算法（BM25）、预算规则（字符上限）、注入方式（按行直接拼）一模一样。
-- 一张表 + 一个 scope 列，这四件事各只有一份实现。
--
-- ── 为什么检索不用 pgvector / zhparser（零扩展）──
-- 目标 PG 17 上一**个扩展都没装**，`CREATE EXTENSION` 会直接失败 ——
-- 而失败发生在迁移里，等于整支迁移回滚、服务起不来。
-- 所以检索走 Go 内的**字符级 2-gram BM25**（server/internal/bot/learn/bm25.go）：
-- 中文不分词也能量化「这条和当前消息有多相关」，代价是全表候选集在应用层算分。
-- 这就是 PickCandidates 硬限 400 行的原因：一次回话最多解 400 条、最多算 400 条，
-- 与「一个人几十条 / 上千条知识」的实际规模相符（喂到十万条的规模不在本版假设内）。
--
-- ── 明文列的取舍（与 0039 的判据一致）──
-- 只有**结构性字段**明文：bot_id / scope / owner_user_id / kind / source /
-- confidence / state / body_sha256 / body_chars / home_node / fed_seq / 时间列。
-- 它们要参与 WHERE / ORDER BY / 唯一索引 / 统计，加密了就只能全表解密再筛。
-- 正文本体（body_cipher）与标题（title_cipher）是密文，列表接口**不返回正文**
-- （防止被顺手打进日志），看正文只能走详情接口。
--
-- 🔒 AAD 命名空间（crypto.LearnAAD）：
--   learn:<bot_id>:<item_id>:body  /  learn:<bot_id>:<item_id>:title
--   - 与 botcred: / persona: / message: 分开：凭据、人设正文、聊天正文、学习条目
--     是四种不同性质的数据，共用一套 MessageCipher 与 KEK，命名空间一混就能
--     「把一条 API Key 的密文搬进知识库并正常解开」，然后它会被拼进 prompt
--     发给上游厂商。AAD 的全部价值就是让这种搬运在解密时失败。
--   - item_id 也必须在 AAD 里：同一条知识被删后重建会拿到新 id，
--     旧密文不该能解到新行上。
--   - title 与 body 分两个 field：两列互换会「形状对、内容错」，最难查。
--
-- ── 关于 id（全局 ID，不是自增小整数）──
-- id = (node_id << 43) | local_seq，与账号 / 消息 / 房间 / 角色卡同一套规则
-- （见 0030_room_directory.sql:19-30、0039_bot_persona.sql:29-36）。
--
-- 🔴 本表的 id 列按需求写的是**裸 BIGINT PRIMARY KEY**，没有 BIGSERIAL，
--    因此没有隐式序列可借。这里显式建一条序列 `bot_learning_items_id_seq`，
--    让写路径能用与 bot_personas **逐字同构**的分配式：
--      SELECT (($1::bigint) << 43) | nextval('bot_learning_items_id_seq')
--    不自己发明「max(id)+1」或「随机 64 位」：前者在并发下必然撞 PK，
--    后者破坏「id 里能读出归属节点」这条联邦前提。
--
-- ⚠️ n0 的节点号是 0，`0<<43|seq == seq`，所以漏了合成在单节点上**看不出来**；
--    到 n1 上，它写的第一条知识会和 n0 的第一条同 id，跨节点复制时 PK 冲突、
--    对端整批回滚。
--
-- ── 唯一索引为什么是**部分**索引 ──
-- 去重的语义是「同一 bot（或同一 bot 的同一人）的**生效**条目里，正文不许重复」。
-- 归档（state='archived'）的行必须让位：否则「删掉一条、再喂同样一条」会撞
-- 23505 —— 而那条内容明明已经不在 prompt 里了，管理员却加不回来。
-- 所以两条唯一索引都带 `WHERE state = 'active'`。
--
-- 本文件在事务里执行（store.go 的 applyOne），不写 BEGIN/COMMIT。
-- 只新增、不改写 0001–0040；幂等（IF NOT EXISTS / DROP CONSTRAINT IF EXISTS + ADD）；
-- 无 UPDATE 回填、无破坏性改列（见 ROLLBACK.md 数据层约束）。
--
-- 历史事故警示（0016_audit_reset_password.sql:1-10，0018_ai_bot.sql:7-9，
-- 0039_bot_persona.sql:42-51）：新增 admin_audit.action 忘了同步 CHECK 枚举
-- → 23514 → 接口 500（甚至「数据已改、响应报错」）。因此本文件 D 段一次性把
-- 当前生效的 **58 值**（0039 的最终形态）逐字保留 + 3 个 learning 动作，
-- 整体重建为 **61 值**。
-- ⚠️ 不是 0018 的 36 值，也不是 0038 的 54 值 —— 照旧基线重建会静默删掉
--    后来加的那些动作（site_filing_update / node_* / manifest_* / federation_* /
--    ticket_revoke / node_drain / node_demote_admins / message_backfill /
--    article_takedown / article_restore / version_announce / bot_persona_*），
--    那些路径的 InsertAudit 会在运行期 23514 → 事务整体回滚 → 500，
--    而 fake DB 的单测不校验 CHECK，测不出来。

-- ── A. 序列（供 (node_id<<43)|local_seq 的 local_seq 那一半）──
-- BIGSERIAL 会隐式建同名序列，本表按需求是裸 BIGINT，所以显式建一条。
-- 幂等：IF NOT EXISTS；已存在时不动（绝不重置，回退重放也不会重号）。
CREATE SEQUENCE IF NOT EXISTS bot_learning_items_id_seq;

-- ── B. bot_learning_items（知识与记忆共用的一张表）──
CREATE TABLE IF NOT EXISTS bot_learning_items (
  -- 全局 ID：(node_id << 43) | local_seq，插入时必须显式合成（见文件头）。
  id            BIGINT      PRIMARY KEY,
  -- 归属机器人。条目随账号走：bot 被删，条目一起消失（与 bot_personas 同款）。
  bot_id        BIGINT      NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
  -- bot = 知识（这个机器人对所有人说的话都一样）
  -- user = 记忆（只属于 owner_user_id 的某个人）
  scope         TEXT        NOT NULL CHECK (scope IN ('bot','user')),
  -- 记忆的归属人。scope='bot' 时必须为空（下面的 scope_ck 兜住）。
  owner_user_id BIGINT      REFERENCES accounts(id) ON DELETE CASCADE,
  -- 知识 / 事实 / 片段 / 关系。本版检索不按 kind 过滤，但对外接口与审计要它。
  kind          TEXT        NOT NULL CHECK (kind IN ('knowledge','fact','episode','relation')),
  -- 🔒 标题密文（AAD field = title）。可空：按段落切出来的块没有标题。
  title_cipher  BYTEA,
  -- 🔒 正文密文（AAD field = body）。必有：空条目不进 prompt，也不该落库。
  body_cipher   BYTEA       NOT NULL,
  -- 正文摘要（明文）：去重键 + 「同一条被重复喂」的判据。
  body_sha256   BYTEA       NOT NULL,
  -- 正文字符数（明文，rune 计数）：喂预算与统计，也是 4000 硬上限的守卫。
  body_chars    INTEGER     NOT NULL CHECK (body_chars > 0 AND body_chars <= 4000),
  -- 来源：CLI 手喂 / 后台 / 批量抽取 / 对话中沉淀。只用于管理端展示与审计。
  source        TEXT        NOT NULL CHECK (source IN ('cli','admin','extract','chat')),
  -- 置信度：BM25 最终分的 0.1 权重（见 bm25.go 的 0.7/0.2/0.1）。
  confidence    NUMERIC(3,2) NOT NULL DEFAULT 1.00 CHECK (confidence BETWEEN 0 AND 1),
  -- 软删：归档后不再参与检索 / 去重，行与密文都留着（可恢复、可审计）。
  state         TEXT        NOT NULL DEFAULT 'active' CHECK (state IN ('active','archived')),
  -- 联邦三件套（与 bot_personas 同义）：
  --   home_node 这一行的归属节点，只有它能改
  --   fed_seq   变更序号，0 = 未编号（本版不建触发器，编号由写路径负责）
  home_node     SMALLINT    NOT NULL,
  fed_seq       BIGINT      NOT NULL DEFAULT 0,
  created_at    TIMESTAMPTZ NOT NULL DEFAULT now(),
  updated_at    TIMESTAMPTZ NOT NULL DEFAULT now(),
  -- 命中后回填，供管理端看「这条知识到底有没有被用过」。
  -- 本版只写不回读（检索路径不因它多一次 UPDATE），列表接口照常展示。
  last_used_at  TIMESTAMPTZ,
  -- scope 与 owner 的一致性是**库层**契约，不靠应用层记得：
  -- 记忆必须有主（否则它就成了「所有人的记忆」），知识必须无主。
  CONSTRAINT bot_learning_scope_ck CHECK (
    (scope = 'bot'  AND owner_user_id IS NULL) OR
    (scope = 'user' AND owner_user_id IS NOT NULL))
);

-- ── C. 三条索引（两条去重键 + 一条检索取候选）──
-- 1) bot 级知识：同一 bot 的 active 条目里，同一份正文只能有一条。
CREATE UNIQUE INDEX IF NOT EXISTS bot_learning_bot_uniq
  ON bot_learning_items (bot_id, body_sha256) WHERE state = 'active' AND scope = 'bot';

-- 2) user 级记忆：同一 bot 的同一人，同一份正文只能有一条。
--    🔴 owner_user_id 必须在键里：否则「A 的事实」与「B 的事实」正文相同时会撞键，
--    表现为 B 的记忆永远存不进去，而 A 的那条在 prompt 里被当成 B 的。
CREATE UNIQUE INDEX IF NOT EXISTS bot_learning_user_uniq
  ON bot_learning_items (bot_id, owner_user_id, body_sha256) WHERE state = 'active' AND scope = 'user';

-- 3) 检索取候选：PickCandidates 的 WHERE 就是 (bot_id, scope, state='active')。
--    部分索引省掉归档行；ORDER BY created_at DESC LIMIT 400 走这条索引后排序。
CREATE INDEX IF NOT EXISTS bot_learning_pick
  ON bot_learning_items (bot_id, scope, state) WHERE state = 'active';

-- ── D. 整体重建 admin_audit_action_check（58 既有 + 3 新增 = 61 值）──
-- DROP 幂等；既有 58 值逐字保留（0039_bot_persona.sql:186-208 原文），
-- 一个都不能漏 —— 漏掉的后果见文件头的历史事故警示。
--
-- 本次新增 3 个值：
--   bot_learning_add    新增一条知识 / 记忆
--   bot_learning_delete 归档一条（软删，state='archived'）
--   bot_learning_import 批量导入（一次写一条审计，不是每块一条）
--
-- ⚠️ 不要顺手扩 httpapi/bot.go 的 botAuditActions 切片 ——
--    bot_test.go:196 断言 len(botAuditActions)==11，加一个就红。
--    新动作放独立切片 botLearningAuditActions（httpapi/bot_learning.go）。
--
-- ⚠️ 这 3 个动作落库时由 httpapi/bot_learning.go 真实写入（不是「先放行后接线」），
--    与 0039 那 4 个 persona 动作的处理方式相同：白名单与写路径**同一版**到位。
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
    -- v0.51.0
    'bot_learning_add','bot_learning_delete','bot_learning_import'
  ));

-- ── E. 自检：五件事都到位了才允许提交 ──────────────────────────
-- 本机没有 PostgreSQL，这些断言未经真库执行（真库验证放在 n0 / 测试库上做）。
-- 它们的价值不在「防御未来的错误」，而在「确认上面几段真的执行了」：
-- applyOne 把整份文件塞进一次 Exec，中间某段被误删时不会有人报错。
DO $$
DECLARE
  col   text;
  key   text;
  act   text;
  total bigint;
BEGIN
  -- E1. 17 列逐条断言。CREATE TABLE IF NOT EXISTS 在表已存在时**整段跳过**，
  --     于是「列少了」在主路径完全无感 —— 迁移报绿，直到第一次写条目才 42703。
  FOREACH col IN ARRAY ARRAY[
    'id', 'bot_id', 'scope', 'owner_user_id', 'kind', 'title_cipher', 'body_cipher',
    'body_sha256', 'body_chars', 'source', 'confidence', 'state',
    'home_node', 'fed_seq', 'created_at', 'updated_at', 'last_used_at'
  ] LOOP
    IF NOT EXISTS (
      SELECT 1 FROM information_schema.columns
       WHERE table_schema = current_schema()
         AND table_name = 'bot_learning_items' AND column_name = col
    ) THEN
      RAISE EXCEPTION '0041: bot_learning_items 缺少列 %（表已存在时 CREATE TABLE IF NOT EXISTS 会整段跳过）', col;
    END IF;
  END LOOP;

  -- E2. 三条索引 + 显式序列。少一条都不会立刻报错：唯一性丢失表现为
  --     「重复条目一直进库」，序列丢失表现为「第一条知识就写不进去」。
  FOREACH key IN ARRAY ARRAY[
    'bot_learning_bot_uniq', 'bot_learning_user_uniq', 'bot_learning_pick'
  ] LOOP
    IF NOT EXISTS (
      SELECT 1 FROM pg_indexes
       WHERE schemaname = current_schema() AND tablename = 'bot_learning_items'
         AND indexname = key
    ) THEN
      RAISE EXCEPTION '0041: bot_learning_items 缺少索引 %', key;
    END IF;
  END LOOP;

  IF to_regclass('bot_learning_items_id_seq') IS NULL THEN
    RAISE EXCEPTION '0041: 序列 bot_learning_items_id_seq 不存在（插条目会 42P01）';
  END IF;

  -- E3. scope 与 owner 的一致性约束必须在：少了它，一条「无主记忆」会落库，
  --     之后所有按 owner 检索都查不到它，而它又占着去重键。
  IF NOT EXISTS (
    SELECT 1 FROM pg_constraint
     WHERE conrelid = 'bot_learning_items'::regclass AND contype = 'c'
       AND conname = 'bot_learning_scope_ck'
  ) THEN
    RAISE EXCEPTION '0041: 缺少 bot_learning_scope_ck（记忆必须有主 / 知识必须无主）';
  END IF;

  -- E4. 白名单：全局只有一条同名约束（多条说明历史迁移留了重复定义）。
  SELECT count(*) INTO total FROM pg_constraint WHERE conname = 'admin_audit_action_check';
  IF total <> 1 THEN
    RAISE EXCEPTION '0041: admin_audit_action_check 约束数 = %，期望恰好 1', total;
  END IF;

  -- E5. 3 个新动作必须在白名单里。用 LIKE 匹配定义文本，宽松但足够：
  --     只可能误报（子串撞名），不可能漏报。
  FOREACH act IN ARRAY ARRAY[
    'bot_learning_add', 'bot_learning_delete', 'bot_learning_import'
  ] LOOP
    IF NOT EXISTS (
      SELECT 1 FROM pg_constraint
       WHERE conrelid = 'admin_audit'::regclass
         AND conname = 'admin_audit_action_check'
         AND pg_get_constraintdef(oid) LIKE '%' || act || '%'
    ) THEN
      RAISE EXCEPTION '0041: admin_audit.action 白名单缺少 %（写审计时会 23514 → 接口 500）', act;
    END IF;
  END LOOP;

  -- 反向断言：既有动作一个都没被漏掉。抽查最容易在「照抄 0018 的 36 值 /
  -- 0038 的 54 值」时丢失的那几个（它们是 0020 以后才加进来的），
  -- 全部命中才允许提交。
  FOREACH act IN ARRAY ARRAY[
    'version_announce', 'article_restore', 'article_takedown', 'message_backfill',
    'node_demote_admins', 'node_drain', 'ticket_revoke', 'federation_replay_event',
    'federation_force_sync', 'federation_peer_remove', 'federation_peer_add',
    'manifest_reject', 'manifest_publish', 'node_revoke', 'node_remove',
    'node_update', 'node_add', 'site_filing_update', 'bot_test_connection',
    'bot_persona_import', 'bot_persona_activate', 'bot_persona_delete', 'bot_persona_export'
  ] LOOP
    IF NOT EXISTS (
      SELECT 1 FROM pg_constraint
       WHERE conrelid = 'admin_audit'::regclass
         AND conname = 'admin_audit_action_check'
         AND pg_get_constraintdef(oid) LIKE '%' || act || '%'
    ) THEN
      RAISE EXCEPTION '0041: admin_audit.action 白名单丢失既有动作 %（23514 → 接口 500）', act;
    END IF;
  END LOOP;
END $$;

-- ══════════════════════════════════════════════════════════════════
-- F. 彻底回退用的 DROP 清单
--
-- 🔴 迁移不回滚，只回滚代码：把读路径切回 v0.50.3（不注入学习条目），
--    本文件的表与序列留着不读就是零影响 —— 那才是默认的回退方式。
--
-- 只有在「必须把 0041 从库里彻底抹掉」时才执行下面这些 ——
-- 顺序不能反：先删索引（它们引用表），再删表，最后把白名单退回 58 值（0039 原文）。
-- 注意白名单那一步无法用 IF EXISTS 表达：DROP 之后必须立刻 ADD 回 58 值，
-- 中间任何时刻的空窗都会让 InsertAudit 全部 23514。
--
--   DROP INDEX IF EXISTS bot_learning_bot_uniq;
--   DROP INDEX IF EXISTS bot_learning_user_uniq;
--   DROP INDEX IF EXISTS bot_learning_pick;
--
--   DROP TABLE IF EXISTS bot_learning_items;   -- 连带 3 条索引与 scope_ck 一起消失
--   DROP SEQUENCE IF EXISTS bot_learning_items_id_seq;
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
--     'bot_persona_import','bot_persona_activate','bot_persona_delete','bot_persona_export'
--   ));
-- ══════════════════════════════════════════════════════════════════
