-- ═══════════════════ 0004_im.sql · v0.8.0 ═══════════════════
-- 只新增、不改写 0001–0003；幂等；可在已有数据上重复执行。
-- 全部语句使用 IF NOT EXISTS / DROP CONSTRAINT IF EXISTS + ADD 等幂等写法；
-- 无 UPDATE 回填、无破坏性改列（见 ROLLBACK.md 数据层约束）。
-- 预置词库幂等唯一锚点 = 0002 既有 sensitive_words_term_uq (term, rule_type, scope)，
-- 种子导入用 INSERT ... ON CONFLICT (term, rule_type, scope) DO NOTHING（rev2）。
-- 所有外键统一 BIGINT（对齐 accounts.id BIGSERIAL）；不引入 users 表 / UUID / gen_random_uuid()。
-- 预置词条不写进本迁移，由 seeds/preset_terms.tsv + store.SeedPresetTerms() 幂等导入。

-- ── A. accounts 扩展列（全部可空 / 带默认值，旧代码零影响）──
ALTER TABLE accounts
  ADD COLUMN IF NOT EXISTS deleted_at              TIMESTAMPTZ,          -- 软删标记；不复用 account_status='disabled'
  ADD COLUMN IF NOT EXISTS searchable_by_username  BOOLEAN NOT NULL DEFAULT TRUE,
  ADD COLUMN IF NOT EXISTS searchable_by_nickname  BOOLEAN NOT NULL DEFAULT TRUE,
  ADD COLUMN IF NOT EXISTS searchable_by_phone     BOOLEAN NOT NULL DEFAULT FALSE; -- 默认关闭 opt-in

CREATE INDEX IF NOT EXISTS accounts_active_searchable_idx
  ON accounts (username_norm)
  WHERE account_status = 'active' AND deleted_at IS NULL;

-- 0002 的 approved_by 是 NO ACTION，硬删会失败 → 改 SET NULL。
ALTER TABLE accounts DROP CONSTRAINT IF EXISTS accounts_approved_by_fkey;
ALTER TABLE accounts ADD CONSTRAINT accounts_approved_by_fkey
  FOREIGN KEY (approved_by) REFERENCES accounts(id) ON DELETE SET NULL;

-- ── B. admin_audit 扩展（词库/全局类操作 target 可空 + action 枚举）──
-- DROP NOT NULL 在列已可空时是无操作（NOTICE），重复执行安全。
ALTER TABLE admin_audit ALTER COLUMN target_id DROP NOT NULL;
ALTER TABLE admin_audit
  ADD COLUMN IF NOT EXISTS detail TEXT NOT NULL DEFAULT '';  -- 结构化 JSON：前后值/范围/时长/原因；绝不写原文明文
ALTER TABLE admin_audit DROP CONSTRAINT IF EXISTS admin_audit_action_check;
ALTER TABLE admin_audit ADD CONSTRAINT admin_audit_action_check
  CHECK (action IN (
    'approve','reject','disable','enable','set_role',                                    -- 既有
    'soft_delete','restore','hard_delete',                                              -- 删除
    'mute','unmute',                                                                     -- 禁言
    'term_create','term_update','term_enable','term_disable','term_delete','term_import_preset',
    'message_view','image_view',                                                         -- 合规查看
    'room_dissolve','room_member_remove','room_transfer'                                  -- 房间治理(P1)
  ));
CREATE INDEX IF NOT EXISTS admin_audit_created_idx ON admin_audit (created_at DESC);
CREATE INDEX IF NOT EXISTS admin_audit_action_idx  ON admin_audit (action, created_at DESC);

-- ── C. sensitive_words 扩展列（复用现成表，不建 sensitive_terms）──
ALTER TABLE sensitive_words
  ADD COLUMN IF NOT EXISTS category    TEXT    NOT NULL DEFAULT 'custom',
  ADD COLUMN IF NOT EXISTS source      TEXT    NOT NULL DEFAULT 'custom',   -- preset / custom
  ADD COLUMN IF NOT EXISTS match_mode  TEXT    NOT NULL DEFAULT 'substring',
  ADD COLUMN IF NOT EXISTS priority    INTEGER NOT NULL DEFAULT 0,
  ADD COLUMN IF NOT EXISTS preset_key  TEXT,                                -- 预置词稳定标识（普通列，非唯一；幂等靠既有 term_uq）
  ADD COLUMN IF NOT EXISTS created_by  BIGINT REFERENCES accounts(id) ON DELETE SET NULL;

ALTER TABLE sensitive_words DROP CONSTRAINT IF EXISTS sensitive_words_source_check;
ALTER TABLE sensitive_words ADD CONSTRAINT sensitive_words_source_check
  CHECK (source IN ('preset','custom'));
ALTER TABLE sensitive_words DROP CONSTRAINT IF EXISTS sensitive_words_match_mode_check;
ALTER TABLE sensitive_words ADD CONSTRAINT sensitive_words_match_mode_check
  CHECK (match_mode IN ('substring','regex','exact'));
ALTER TABLE sensitive_words DROP CONSTRAINT IF EXISTS sensitive_words_category_check;
ALTER TABLE sensitive_words ADD CONSTRAINT sensitive_words_category_check
  CHECK (category IN (
    'abuse','ad_solicit','gambling_scam','spam_link','privacy_pattern','illegal_goods','custom'
  ));
-- reject 只作用用户名；replace 只作用消息；'both' 允许，由 handler 严格解释。
ALTER TABLE sensitive_words DROP CONSTRAINT IF EXISTS sensitive_words_rule_scope_check;
ALTER TABLE sensitive_words ADD CONSTRAINT sensitive_words_rule_scope_check
  CHECK ( (rule_type = 'reject'  AND scope <> 'message')
       OR (rule_type = 'replace' AND scope <> 'username') );

-- 🔴 幂等唯一锚点 = 0002 既有唯一索引 sensitive_words_term_uq (term, rule_type, scope)，
--    保留不变、不再另建唯一约束（主理人 rev2 确认）；种子导入用
--    INSERT ... ON CONFLICT (term, rule_type, scope) DO NOTHING。
CREATE INDEX IF NOT EXISTS sensitive_words_active_idx
  ON sensitive_words (rule_type, scope, enabled, priority) WHERE enabled;
CREATE INDEX IF NOT EXISTS sensitive_words_source_category_idx
  ON sensitive_words (source, category) WHERE source = 'preset';   -- 后台按类别筛选 / 停用 / 重导

-- ── D. 设备（逐设备送达标记的前提）──
CREATE TABLE IF NOT EXISTS devices (
  id            BIGSERIAL PRIMARY KEY,
  account_id    BIGINT NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
  device_key    TEXT   NOT NULL,                 -- 客户端稳定 UUID，localStorage
  name          TEXT   NOT NULL DEFAULT '',
  created_at    TIMESTAMPTZ NOT NULL DEFAULT now(),
  last_seen_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
  revoked_at    TIMESTAMPTZ
);
CREATE UNIQUE INDEX IF NOT EXISTS devices_account_key_uq ON devices (account_id, device_key);
CREATE UNIQUE INDEX IF NOT EXISTS devices_key_uq          ON devices (device_key);
CREATE INDEX IF NOT EXISTS devices_account_idx            ON devices (account_id) WHERE revoked_at IS NULL;

ALTER TABLE sessions
  ADD COLUMN IF NOT EXISTS device_id BIGINT REFERENCES devices(id) ON DELETE SET NULL;

-- ── E. 好友关系（双向两行）与好友申请 ──
CREATE TABLE IF NOT EXISTS friendships (
  owner_id   BIGINT NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
  friend_id  BIGINT NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
  alias      TEXT   NOT NULL DEFAULT '',             -- 各自可存自己的备注名
  status     TEXT   NOT NULL DEFAULT 'active' CHECK (status IN ('active','dissolved')),
  created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  PRIMARY KEY (owner_id, friend_id),
  CHECK (owner_id <> friend_id)
);
CREATE INDEX IF NOT EXISTS friendships_reverse_idx ON friendships (friend_id) WHERE status = 'active';

CREATE TABLE IF NOT EXISTS friend_requests (
  id          BIGSERIAL PRIMARY KEY,
  from_id     BIGINT NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
  to_id       BIGINT NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
  note        TEXT   NOT NULL DEFAULT '',
  status      TEXT   NOT NULL DEFAULT 'pending'
              CHECK (status IN ('pending','accepted','rejected','cancelled','expired')),
  created_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
  handled_at  TIMESTAMPTZ,
  CHECK (from_id <> to_id),
  CHECK (char_length(note) <= 200)                  -- 申请备注 ≤200 字
);
CREATE UNIQUE INDEX IF NOT EXISTS friend_requests_pending_uq
  ON friend_requests (from_id, to_id) WHERE status = 'pending';   -- 重复申请去重
CREATE INDEX IF NOT EXISTS friend_requests_inbox_idx
  ON friend_requests (to_id, status, created_at DESC);
CREATE INDEX IF NOT EXISTS friend_requests_cooldown_idx
  ON friend_requests (from_id, to_id, handled_at DESC);            -- 拒绝后 24h 冷却

-- ── F. 持久聊天室 / 成员 / 邀请 ──
CREATE TABLE IF NOT EXISTS rooms (
  id            BIGSERIAL PRIMARY KEY,
  name          TEXT NOT NULL CHECK (char_length(name) BETWEEN 1 AND 32),
  owner_id      BIGINT REFERENCES accounts(id) ON DELETE SET NULL,
  status        TEXT NOT NULL DEFAULT 'active' CHECK (status IN ('active','dissolved')),
  max_members   INTEGER NOT NULL DEFAULT 200 CHECK (max_members BETWEEN 2 AND 200),
  created_at    TIMESTAMPTZ NOT NULL DEFAULT now(),
  dissolved_at  TIMESTAMPTZ
);
CREATE INDEX IF NOT EXISTS rooms_owner_idx  ON rooms (owner_id);
CREATE INDEX IF NOT EXISTS rooms_status_idx ON rooms (status, created_at DESC);

CREATE TABLE IF NOT EXISTS room_members (
  room_id    BIGINT NOT NULL REFERENCES rooms(id)     ON DELETE CASCADE,
  account_id BIGINT NOT NULL REFERENCES accounts(id)  ON DELETE CASCADE,
  role       TEXT NOT NULL DEFAULT 'member' CHECK (role IN ('owner','admin','member')),
  joined_at  TIMESTAMPTZ NOT NULL DEFAULT now(),       -- 补推下界
  left_at    TIMESTAMPTZ,
  PRIMARY KEY (room_id, account_id)
);
CREATE INDEX IF NOT EXISTS room_members_account_idx
  ON room_members (account_id) WHERE left_at IS NULL;

CREATE TABLE IF NOT EXISTS room_invitations (
  id          BIGSERIAL PRIMARY KEY,
  room_id     BIGINT NOT NULL REFERENCES rooms(id)     ON DELETE CASCADE,
  inviter_id  BIGINT NOT NULL REFERENCES accounts(id)  ON DELETE CASCADE,
  invitee_id  BIGINT NOT NULL REFERENCES accounts(id)  ON DELETE CASCADE,
  status      TEXT NOT NULL DEFAULT 'pending'
              CHECK (status IN ('pending','accepted','rejected','expired')),
  created_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
  expires_at  TIMESTAMPTZ NOT NULL DEFAULT (now() + interval '7 days'),  -- 7 天自动过期
  handled_at  TIMESTAMPTZ,
  CHECK (inviter_id <> invitee_id)
);
CREATE UNIQUE INDEX IF NOT EXISTS room_invitations_pending_uq
  ON room_invitations (room_id, invitee_id) WHERE status = 'pending';
CREATE INDEX IF NOT EXISTS room_invitations_inbox_idx
  ON room_invitations (invitee_id, status, created_at DESC);
CREATE INDEX IF NOT EXISTS room_invitations_expiry_idx
  ON room_invitations (expires_at) WHERE status = 'pending';

-- ── G. 禁言（判定式，无需定时任务）──
-- 「行存在」= 处于禁言；mute_until IS NULL = 永久；到期由发送前查询判定自动解禁。
CREATE TABLE IF NOT EXISTS mutes (
  id           BIGSERIAL PRIMARY KEY,
  account_id   BIGINT NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
  scope        TEXT NOT NULL CHECK (scope IN ('global','room')),
  room_id      BIGINT REFERENCES rooms(id) ON DELETE CASCADE,
  mute_until   TIMESTAMPTZ,                        -- NULL = 永久
  reason       TEXT NOT NULL DEFAULT '',
  created_by   BIGINT REFERENCES accounts(id) ON DELETE SET NULL,
  created_at   TIMESTAMPTZ NOT NULL DEFAULT now(),
  CHECK ( (scope = 'global' AND room_id IS NULL)
       OR (scope = 'room'   AND room_id IS NOT NULL) )
);
CREATE UNIQUE INDEX IF NOT EXISTS mutes_global_uq ON mutes (account_id) WHERE scope = 'global';
CREATE UNIQUE INDEX IF NOT EXISTS mutes_room_uq   ON mutes (account_id, room_id) WHERE scope = 'room';
CREATE INDEX IF NOT EXISTS mutes_active_idx       ON mutes (account_id, scope, mute_until);
-- 注：room_members 不存 muted_until，避免双源；房间禁言统一由此表 + scope='room' 表达。

-- ── H. 消息（密文持久化）与逐设备送达 ──
CREATE TABLE IF NOT EXISTS messages (
  id                BIGSERIAL PRIMARY KEY,          -- 全局单调，用于排序 / 游标
  message_id        TEXT NOT NULL UNIQUE,           -- 对外 ID，客户端幂等去重
  client_msg_id     TEXT,                          -- 发送方幂等键
  conversation_type TEXT NOT NULL CHECK (conversation_type IN ('direct','room')),
  conversation_key  TEXT NOT NULL,                 -- 'd:<lo>:<hi>' / 'r:<room_id>'
  sender_id         BIGINT REFERENCES accounts(id) ON DELETE SET NULL,  -- 硬删后墓碑展示
  peer_id           BIGINT REFERENCES accounts(id) ON DELETE SET NULL,  -- direct 的对方
  room_id           BIGINT REFERENCES rooms(id)    ON DELETE CASCADE,   -- room
  kind              TEXT NOT NULL CHECK (kind IN ('text','image','system')),
  content_cipher    BYTEA NOT NULL,                -- [ver:1][nonce:12][GCM(替换后文本)]
  blob_id           TEXT,                          -- 纯 TEXT 无 FK：blob 过期不影响消息
  key_version       SMALLINT NOT NULL DEFAULT 1,   -- KEK 版本，供轮换
  hit_count         SMALLINT NOT NULL DEFAULT 0,   -- 仅元数据，绝无原文
  created_at        TIMESTAMPTZ NOT NULL DEFAULT now(),
  CHECK ( (conversation_type = 'direct' AND peer_id IS NOT NULL AND room_id IS NULL)
       OR (conversation_type = 'room'   AND room_id IS NOT NULL AND peer_id IS NULL) ),
  CHECK ( (kind = 'image' AND blob_id IS NOT NULL) OR (kind <> 'image' AND blob_id IS NULL) )
);
CREATE UNIQUE INDEX IF NOT EXISTS messages_client_idem_uq
  ON messages (sender_id, client_msg_id) WHERE client_msg_id IS NOT NULL;
CREATE INDEX IF NOT EXISTS messages_conversation_idx ON messages (conversation_key, id);
CREATE INDEX IF NOT EXISTS messages_created_idx      ON messages (created_at, id);   -- 补推窗口
CREATE INDEX IF NOT EXISTS messages_room_idx         ON messages (room_id, created_at, id);

CREATE TABLE IF NOT EXISTS message_deliveries (
  message_id   BIGINT NOT NULL REFERENCES messages(id)  ON DELETE CASCADE,
  account_id   BIGINT NOT NULL REFERENCES accounts(id)  ON DELETE CASCADE,
  device_id    BIGINT NOT NULL REFERENCES devices(id)   ON DELETE CASCADE,
  delivered_at TIMESTAMPTZ,                             -- NULL = 未送达
  created_at   TIMESTAMPTZ NOT NULL DEFAULT now(),
  PRIMARY KEY (message_id, device_id)                  -- 逐设备独立标记
);
CREATE INDEX IF NOT EXISTS message_deliveries_pending_idx
  ON message_deliveries (device_id, message_id) WHERE delivered_at IS NULL;
CREATE INDEX IF NOT EXISTS message_deliveries_account_idx
  ON message_deliveries (account_id, delivered_at);

-- ── I. 头像 / 图片对象元数据 + 文件删除重试队列 ──
CREATE TABLE IF NOT EXISTS avatars (
  object_key  TEXT PRIMARY KEY,                    -- avatars/<account_id>/<object_key>，明文 JPEG
  account_id  BIGINT NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
  width       INTEGER NOT NULL, height INTEGER NOT NULL,
  byte_size   INTEGER NOT NULL, mime TEXT NOT NULL DEFAULT 'image/jpeg',
  sha256      BYTEA   NOT NULL, created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS avatars_account_idx ON avatars (account_id, created_at DESC);

CREATE TABLE IF NOT EXISTS image_blobs (
  blob_id          TEXT PRIMARY KEY,
  owner_id         BIGINT REFERENCES accounts(id) ON DELETE CASCADE,
  conversation_key TEXT NOT NULL,                  -- 下载鉴权：会话成员校验
  storage_path     TEXT NOT NULL,                  -- images/<YYYY>/<MM>/<blob_id>.bin（密文）
  byte_size        INTEGER NOT NULL,
  width            INTEGER NOT NULL DEFAULT 0, height INTEGER NOT NULL DEFAULT 0,
  mime             TEXT NOT NULL DEFAULT 'image/jpeg',
  sha256           BYTEA   NOT NULL,                 -- 明文图片 SHA256，供幂等重传
  key_version      SMALLINT NOT NULL DEFAULT 1,
  expires_at       TIMESTAMPTZ NOT NULL,           -- now() + 30d
  created_at       TIMESTAMPTZ NOT NULL DEFAULT now(),
  purged_at        TIMESTAMPTZ
);
CREATE INDEX IF NOT EXISTS image_blobs_expiry_idx ON image_blobs (expires_at) WHERE purged_at IS NULL;
CREATE INDEX IF NOT EXISTS image_blobs_sha_idx    ON image_blobs (sha256);
CREATE INDEX IF NOT EXISTS image_blobs_conv_idx   ON image_blobs (conversation_key);

CREATE TABLE IF NOT EXISTS file_delete_queue (
  path        TEXT PRIMARY KEY,
  attempts    SMALLINT NOT NULL DEFAULT 0,
  last_error  TEXT NOT NULL DEFAULT '',
  created_at  TIMESTAMPTZ NOT NULL DEFAULT now()
);

-- ── J. 预置词库：本迁移不写任何真实词条 ──
-- 真实词条见 server/internal/store/seeds/preset_terms.tsv（6 类约 280 条，独立交付）。
-- 启动 / 后台「一键导入」调用 store.SeedPresetTerms(ctx)：
--   INSERT INTO sensitive_words (term, rule_type, scope, category, match_mode, source, preset_key, priority)
--   VALUES (...) ON CONFLICT (term, rule_type, scope) DO NOTHING;
-- 幂等唯一锚点 = 0002 既有 sensitive_words_term_uq (term, rule_type, scope)（主理人 rev2 确认）；
-- Pi 库 sensitive_words 当前 0 行，重复启动 / 重导 inserted=0，不产生重复行。
-- source='preset'，后台可停用 / 删除 / 重导（重导命中既有唯一约束即跳过）。
-- 只放通用运营治理词，明确排除政治敏感词表。
