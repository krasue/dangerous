-- ═══════════════════ 0039_bot_persona.sql · v0.47.0 ═══════════════════
-- P1 角色卡：bot_personas 表 + bot_profiles.persona_id + 审计白名单 54 → 58 值。
--
-- 设计见 docs/DESIGN-bot-persona-memory-v1.0.md §3（角色卡规范）/ §4（存储）/ §5.1。
--
-- ── 为什么 md 不是存储格式 ──
-- 导出用 md、导入收 md，但**真源是加密字节**：`body_cipher` 存整份 markdown 原文
-- （保证「导出与导入一致」，渲染器以后改了也不会让存量卡变形），
-- `parsed_cipher` 存解析后的分区 JSON（运行时快路径，不必每次解密后重新解析），
-- `front_cipher` 存规范化后的 front-matter JSON（可空：无 front-matter 的降级卡没有这一段）。
-- 三份都是密文，同一套 MessageCipher，AAD 分开绑：
--   crypto.PersonaAAD → persona:<bot_id>:<persona_id>:<body|parsed|front>
--
-- 🔴 三字段为什么必须分开绑 AAD 而不是只绑 persona_id：正文、解析结果、front-matter
--    是三份独立密文，若只绑 id，它们之间可以互换 —— 把正文塞进 parsed 列照样解得开，
--    运行时读到的是「形状对、内容错」的东西，最难查。
--
-- ── 明文列的取舍 ──
-- 只有**结构性字段**明文：slug / title / spec_version / card_version /
-- content_rating / byte_size / body_sha256 / scan_result / is_active / 联邦三件套。
-- 列表页要按 bot 筛、按评级打标、按版本比较、按 sha256 判重复，这些加密了就只能
-- 全表解密再排序（一个人几十张卡没事，一万张就是每次刷新解一万次）。
-- title 是卡片名字（「袖章先生」），是给人看的索引项，与昵称同类；
-- 正文里的任何内容都不进明文列。
--
-- 🔴 scan_result 只存 {rule_id, offset}，**绝不存命中片段**（设计 §3.5）：
--    存片段等于把越狱原文二次明文落库，而它是全库最不该被明文检索到的东西。
--
-- ── 关于 id ──
-- id = (node_id << 43) | local_seq，与账号 / 消息 / 房间同一套全局 ID 规则
-- （见 0030_room_directory.sql:19-30）。BIGSERIAL 在这里只提供那一半
-- 「local_seq 从哪来」，插入时**必须**按下式合成，不能直接用 DEFAULT：
--   INSERT INTO bot_personas (id, ...) VALUES (($1::bigint << 43) | nextval('bot_personas_id_seq'), ...)
-- 与 rooms.go:124 逐字同构。漏了合成的后果：n1 上建的第 1 张卡与 n0 上的第 1 张卡
-- 同 id —— 跨节点复制时 PK 冲突，对端整批回滚。n0 的节点号是 0，
-- 所以 `0 << 43 | seq == seq`，n0 上两者等价，这个错在本机开发时**看不出来**。
--
-- 本文件在事务里执行（store.go 的 applyOne），不写 BEGIN/COMMIT。
-- 只新增、不改写 0001–0038；幂等（IF NOT EXISTS / DROP CONSTRAINT IF EXISTS + ADD）；
-- 无 UPDATE 回填、无破坏性改列（见 ROLLBACK.md 数据层约束）。
--
-- 历史事故警示（0016_audit_reset_password.sql:1-10，0018_ai_bot.sql:7-9 转述）：
-- 新增 admin_audit.action 忘了同步 CHECK 枚举 → 23514 → 接口 500
-- （甚至「数据已改、响应报错」）。因此本文件 D 段一次性把当前生效的
-- **54 值**（0038 的最终形态）逐字保留 + 4 个 persona 动作，整体重建为 58 值。
-- ⚠️ 注意：不是 0018 的 36 值。0018 之后白名单被 0020/0021/0032/0033/0038 各扩过一次，
--    照 36 值重建会静默删掉 18 个现存动作（site_filing_update / node_* / manifest_* /
--    federation_* / ticket_revoke / node_drain / node_demote_admins / message_backfill /
--    article_takedown / article_restore / version_announce），
--    那些路径的 InsertAudit 会在运行期 23514 → 事务整体回滚 → 500，
--    而 fake DB 的单测不校验 CHECK，测不出来。

-- ── A. bot_personas（角色卡主表）──
CREATE TABLE IF NOT EXISTS bot_personas (
  -- 全局 ID：(node_id << 43) | local_seq，插入时必须显式合成（见文件头）。
  id              BIGSERIAL   PRIMARY KEY,
  -- 归属机器人。卡随账号走：bot 被删，卡一起消失（与 bot_model_slots 同款）。
  bot_id          BIGINT      NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
  -- 文件名 slug，也是 front-matter 缺省 id 的来源：^[a-z0-9][a-z0-9_-]{0,63}$。
  slug            TEXT        NOT NULL,
  -- 明文卡片名（front-matter 的 name / 无 front-matter 时的文件名）。
  -- 它是列表页的显示项与筛选键，与账号昵称同类；正文一个字都不在这里。
  title           TEXT        NOT NULL,
  spec_version    TEXT        NOT NULL DEFAULT 'dangerous-rolecard/v1',
  -- 每保存一次 +1；历史版本不删（保留 = 可回滚到上一版人设）。
  card_version    INT         NOT NULL DEFAULT 1,

  -- 🔒 三份密文（AAD 见文件头）
  body_cipher     BYTEA       NOT NULL,          -- 整份 md 原文，导出时原样回给管理员
  parsed_cipher   BYTEA       NOT NULL,          -- 解析后的分区 JSON
  front_cipher    BYTEA,                          -- front-matter 规范化 JSON；降级卡为 NULL

  -- 明文评级：mature 强制打标（设计 §0 D-6），管理端二次确认。
  content_rating  TEXT        NOT NULL DEFAULT 'general',

  -- 字节数 + 摘要都是明文：前者喂判重与配额，后者用于「同一张卡被重复上传」去重。
  byte_size       INT         NOT NULL,
  body_sha256     BYTEA       NOT NULL,

  -- 危险内容命中：只有 [{rule_id, offset, level}]，绝不存片段。
  scan_result     JSONB       NOT NULL DEFAULT '{}'::jsonb,
  -- warn 级命中（记忆投毒）需要管理端勾选确认才能启用。
  scan_ack        BOOLEAN     NOT NULL DEFAULT FALSE,

  -- 同一 bot 同时只有一张生效卡：激活新版本 = 旧行 is_active=false，不删行。
  is_active       BOOLEAN     NOT NULL DEFAULT TRUE,

  -- 联邦三件套（与 moments / articles / rooms 同义）：
  --   home_node  这一行的归属节点，只有它能改
  --   fed_seq    变更序号，0 = 未编号（本版不建触发器，编号由写路径负责）
  --   origin_node 副本来源节点，NULL = 本机产生
  home_node       SMALLINT    NOT NULL DEFAULT 0,
  fed_seq         BIGINT      NOT NULL DEFAULT 0,
  origin_node     SMALLINT,

  created_by      BIGINT,
  updated_by      BIGINT,
  created_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
  updated_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
  -- 软删：卡里含加密正文与历史版本，硬删会留下永远解不开的孤儿审计记录。
  deleted_at      TIMESTAMPTZ,

  CONSTRAINT bot_personas_rating_check
    CHECK (content_rating IN ('general', 'teen', 'mature')),
  -- 硬上限 64 KiB（设计 §3.4）：库层也挡一道，别只信应用层。
  CONSTRAINT bot_personas_size_check
    CHECK (byte_size BETWEEN 0 AND 65536),
  -- sha256 必须是 32 字节。长度错了说明写路径把 hex 串直接塞进了 BYTEA，
  -- 那种行永远无法用来判重（比较的是 64 个 ASCII 字节而不是 32 字节摘要）。
  CONSTRAINT bot_personas_sha256_check
    CHECK (octet_length(body_sha256) = 32),
  CONSTRAINT bot_personas_version_check
    CHECK (card_version >= 1),
  CONSTRAINT bot_personas_node_check
    CHECK (home_node BETWEEN 0 AND 1023),
  -- slug / title 只做长度约束，**不做正则**：正则的唯一真源是 bot.Parse（E_SLUG），
  -- 库里再写一份，两边一旦漂移就是「迁移绿、导入 500」——
  -- 正是本文件头那条 23514 事故的同构版本。长度是安全的下界，不会与 Go 侧冲突。
  CONSTRAINT bot_personas_slug_len_check
    CHECK (char_length(slug) BETWEEN 1 AND 64),
  CONSTRAINT bot_personas_title_len_check
    CHECK (char_length(title) BETWEEN 1 AND 64)
);

-- ── B. 三条索引（唯一性 + 联邦游标）──
-- 1) 同一 bot 的同一 slug 的同一版本只能有一条：这是「重放同一版」的幂等键，
--    也是联邦复制落库时的 ON CONFLICT 目标。
CREATE UNIQUE INDEX IF NOT EXISTS bot_personas_slug_version_uniq
  ON bot_personas (bot_id, slug, card_version);

-- 2) 同一 bot 同时只有一张 is_active 卡（部分唯一索引：多行 is_active=false 的历史版本不参与）。
--    插第二张 active 卡 → 23505。这条是「激活」动作的原子性来源：
--    不需要先 UPDATE 再 INSERT 的两步事务，写错就插不进去。
CREATE UNIQUE INDEX IF NOT EXISTS bot_personas_one_active_uniq
  ON bot_personas (bot_id)
  WHERE is_active AND deleted_at IS NULL;

-- 3) 同一 bot 的 active slug 不重复（设计 §5.1 原文）。
--    ⚠️ 严格说它被 2) 蕴含（每个 bot 只有一张 active 卡时，slug 不可能重复），
--    保留它是为了**按 slug 直查 active 卡**这条读路径能走索引，
--    同时也是 2) 万一被将来的迁移放宽时的第二道闸。不要当成冗余随手删掉。
CREATE UNIQUE INDEX IF NOT EXISTS bot_personas_active_slug_uniq
  ON bot_personas (bot_id, slug)
  WHERE is_active AND deleted_at IS NULL;

-- 4) 联邦增量拉取：只扫编过号的行（fed_seq > 0）。
CREATE INDEX IF NOT EXISTS bot_personas_fed_seq_idx
  ON bot_personas (bot_id, fed_seq)
  WHERE fed_seq > 0;

-- ── C. bot_profiles 加 persona_id ──
-- 🔴 NULL 完全等同 v0.46 行为 —— 这是本版「可回滚」的结构保证：
--    UPDATE bot_profiles SET persona_id = NULL 即恢复旧行为，不必删表、不必回退迁移。
--    ON DELETE SET NULL 与之配套：删卡不该连带删掉 bot 配置（那会让 bot 消失），
--    只让它回到「没有人设」的 v0.46 形态。
ALTER TABLE bot_profiles
  ADD COLUMN IF NOT EXISTS persona_id BIGINT
  REFERENCES bot_personas(id) ON DELETE SET NULL;

-- FK 的反向查找索引：ON DELETE SET NULL 要按 persona_id 扫 bot_profiles。
-- bot_profiles 现在很小（一行一个 bot），但没有索引时删卡的代价是整表扫，
-- 而且会在删除时刻对全表加锁 —— 加一条部分索引的成本几乎为零。
CREATE INDEX IF NOT EXISTS bot_profiles_persona_idx
  ON bot_profiles (persona_id)
  WHERE persona_id IS NOT NULL;

-- ── D. 整体重建 admin_audit_action_check（54 既有 + 4 新增 = 58 值）──
-- DROP 幂等；既有 54 值逐字保留（0038_version_announcements.sql:48-70 原文），
-- 一个都不能漏 —— 漏掉的后果见文件头的历史事故警示。
--
-- 本次新增 4 个值（设计 §5.5 P1）：
--   bot_persona_import   管理员导入角色卡（上传 → 预览 → 确认入库）
--   bot_persona_activate 切换到某个历史版本
--   bot_persona_delete   软删一张卡
--   bot_persona_export   导出卡片 md
--
-- ⚠️ 不要顺手扩 httpapi/bot.go 的 botAuditActions 切片 ——
--    bot_test.go:196 断言 len(botAuditActions)==11，加一个就红。
--    新动作放独立的 botPersonaAuditActions 切片（设计 §5.5 / §9）。
--
-- ⚠️ 这 4 个动作在 0039 落库时还没有任何代码写入，属于「先放行、后接线」：
--    白名单多一个值不会影响任何既有路径，但接线时忘了加进来就是 23514 → 500，
--    所以这里必须一次放全（与 0018 的 bot_test_connection 同一处理方式）。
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
    -- v0.47.0
    'bot_persona_import','bot_persona_activate','bot_persona_delete','bot_persona_export'
  ));

-- ── E. 自检：四件事都到位了才允许提交 ──────────────────────────
-- 本机没有 PostgreSQL，这些断言未经真库执行（真库验证放在 n0 上做）。
-- 它们的价值不在「防御未来的错误」，而在「确认上面几段真的执行了」：
-- applyOne 把整份文件塞进一次 Exec，中间某段被误删时不会有人报错。
DO $$
DECLARE
  col   text;
  key   text;
  act   text;
  total bigint;
BEGIN
  -- E1. 23 列逐条断言（不是只断言「特别重要」的那几列）。
  --     CREATE TABLE IF NOT EXISTS 在表已存在时**整段跳过**，
  --     于是「列少了」在主路径完全无感 —— 迁移报绿，直到第一次写卡才 42703。
  FOREACH col IN ARRAY ARRAY[
    'id', 'bot_id', 'slug', 'title', 'spec_version', 'card_version',
    'body_cipher', 'parsed_cipher', 'front_cipher', 'content_rating',
    'byte_size', 'body_sha256', 'scan_result', 'scan_ack', 'is_active',
    'home_node', 'fed_seq', 'origin_node',
    'created_by', 'updated_by', 'created_at', 'updated_at', 'deleted_at'
  ] LOOP
    IF NOT EXISTS (
      SELECT 1 FROM information_schema.columns
       WHERE table_schema = current_schema()
         AND table_name = 'bot_personas' AND column_name = col
    ) THEN
      RAISE EXCEPTION '0039: bot_personas 缺少列 %（表已存在时 CREATE TABLE IF NOT EXISTS 会整段跳过）', col;
    END IF;
  END LOOP;

  -- E2. 四条索引。少一条都不会立刻报错：唯一性丢失表现为「插得进去」，
  --     联邦游标丢失表现为「拉取变慢」，都是半年后才被发现的类型。
  FOREACH key IN ARRAY ARRAY[
    'bot_personas_slug_version_uniq', 'bot_personas_one_active_uniq',
    'bot_personas_active_slug_uniq', 'bot_personas_fed_seq_idx'
  ] LOOP
    IF NOT EXISTS (
      SELECT 1 FROM pg_indexes
       WHERE schemaname = current_schema() AND tablename = 'bot_personas'
         AND indexname = key
    ) THEN
      RAISE EXCEPTION '0039: bot_personas 缺少索引 %', key;
    END IF;
  END LOOP;

  -- E3. bot_profiles.persona_id + 那条 FK（含 ON DELETE SET NULL）。
  --     少了 FK 不会报错，只会留下「指向已删卡片」的悬空 id，
  --     运行时表现为「人设凭空消失但 bot 配置明明指向它」。
  IF NOT EXISTS (
    SELECT 1 FROM information_schema.columns
     WHERE table_schema = current_schema()
       AND table_name = 'bot_profiles' AND column_name = 'persona_id'
  ) THEN
    RAISE EXCEPTION '0039: bot_profiles.persona_id 未建立';
  END IF;

  IF NOT EXISTS (
    SELECT 1 FROM pg_constraint
     WHERE conrelid = 'bot_profiles'::regclass AND contype = 'f'
       AND pg_get_constraintdef(oid) LIKE '%REFERENCES bot_personas(id)%'
       AND pg_get_constraintdef(oid) LIKE '%ON DELETE SET NULL%'
  ) THEN
    RAISE EXCEPTION '0039: bot_profiles.persona_id 缺少 ON DELETE SET NULL 外键';
  END IF;

  -- E4. 白名单：全局只有一条同名约束（多条说明历史迁移留了重复定义）。
  SELECT count(*) INTO total FROM pg_constraint WHERE conname = 'admin_audit_action_check';
  IF total <> 1 THEN
    RAISE EXCEPTION '0039: admin_audit_action_check 约束数 = %，期望恰好 1', total;
  END IF;

  -- 4 个新动作必须在白名单里。用 LIKE 匹配定义文本，宽松但足够：
  -- 只可能误报（子串撞名），不可能漏报。
  FOREACH act IN ARRAY ARRAY[
    'bot_persona_import', 'bot_persona_activate', 'bot_persona_delete', 'bot_persona_export'
  ] LOOP
    IF NOT EXISTS (
      SELECT 1 FROM pg_constraint
       WHERE conrelid = 'admin_audit'::regclass
         AND conname = 'admin_audit_action_check'
         AND pg_get_constraintdef(oid) LIKE '%' || act || '%'
    ) THEN
      RAISE EXCEPTION '0039: admin_audit.action 白名单缺少 %（写审计时会 23514 → 接口 500）', act;
    END IF;
  END LOOP;

  -- 反向断言：既有动作一个都没被漏掉。抽查最容易在「照抄 0018 的 36 值」时丢失的
  -- 那几个（它们是 0020 以后才加进来的），全部命中才允许提交。
  FOREACH act IN ARRAY ARRAY[
    'version_announce', 'article_restore', 'article_takedown', 'message_backfill',
    'node_demote_admins', 'node_drain', 'ticket_revoke', 'federation_replay_event',
    'federation_force_sync', 'federation_peer_remove', 'federation_peer_add',
    'manifest_reject', 'manifest_publish', 'node_revoke', 'node_remove',
    'node_update', 'node_add', 'site_filing_update', 'bot_test_connection'
  ] LOOP
    IF NOT EXISTS (
      SELECT 1 FROM pg_constraint
       WHERE conrelid = 'admin_audit'::regclass
         AND conname = 'admin_audit_action_check'
         AND pg_get_constraintdef(oid) LIKE '%' || act || '%'
    ) THEN
      RAISE EXCEPTION '0039: admin_audit.action 白名单丢失既有动作 %（23514 → 接口 500）', act;
    END IF;
  END LOOP;
END $$;

-- ══════════════════════════════════════════════════════════════════
-- F. 彻底回退用的 DROP 清单（设计 §10）
--
-- 🔴 迁移不回滚，只回滚代码：`UPDATE bot_profiles SET persona_id = NULL`
--    即恢复 v0.46 行为，本文件的表和列留着不读就是零影响。
--
-- 只有在「必须把 0039 从库里彻底抹掉」时才执行下面这些 ——
-- 顺序不能反：先撤 persona_id（它引用 bot_personas），再删表，
-- 最后把白名单退回 54 值（0038 原文）。
-- 注意白名单那一步无法用 IF EXISTS 表达：DROP 之后必须立刻 ADD 回 54 值，
-- 中间任何时刻的空窗都会让 InsertAudit 全部 23514。
--
--   ALTER TABLE bot_profiles DROP CONSTRAINT IF EXISTS bot_profiles_persona_id_fkey;
--   DROP INDEX IF EXISTS bot_profiles_persona_idx;
--   ALTER TABLE bot_profiles DROP COLUMN IF EXISTS persona_id;
--
--   DROP TABLE IF EXISTS bot_personas;   -- 连带四条索引一起消失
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
--     'version_announce'
--   ));
-- ══════════════════════════════════════════════════════════════════
