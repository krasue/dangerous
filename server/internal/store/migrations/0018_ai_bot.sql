-- ═══════════════════ 0018_ai_bot.sql · v0.19.0 ═══════════════════
-- 服务端内置 AI 机器人：账号种类、机器人配置、三模型槽位、调用日志、审计白名单。
-- 只新增、不改写 0001–0017；幂等（全部 IF NOT EXISTS / DROP+ADD / ON CONFLICT DO NOTHING）；
-- 无 UPDATE 回填、无破坏性改列（见 ROLLBACK.md 数据层约束）。
-- 风格对齐 0004_im.sql:1-8 与 0017_push_subscriptions.sql。
--
-- 历史事故警示（0016_audit_reset_password.sql:1-10）：新增 admin_audit.action
-- 忘了同步 CHECK 枚举 → 23514 → 接口 500（甚至「数据已改、响应报错」）。
-- 因此本文件 F 段一次性把 24 个既有值 + 12 个 bot_* 值整体重建为 36 值白名单。

-- ── A. accounts 加列（human / bot 枚举，存量账号靠 DEFAULT 零影响）──
ALTER TABLE accounts
  ADD COLUMN IF NOT EXISTS account_kind TEXT NOT NULL DEFAULT 'human';

ALTER TABLE accounts DROP CONSTRAINT IF EXISTS accounts_account_kind_check;
ALTER TABLE accounts ADD CONSTRAINT accounts_account_kind_check
  CHECK (account_kind IN ('human', 'bot'));

CREATE INDEX IF NOT EXISTS accounts_kind_active_idx
  ON accounts (account_kind)
  WHERE account_status = 'active' AND deleted_at IS NULL;

-- ── B. bot_profiles（1:1 挂 accounts，primary_slot 是唯一持久化主槽指针）──
CREATE TABLE IF NOT EXISTS bot_profiles (
  account_id       BIGINT      PRIMARY KEY REFERENCES accounts(id) ON DELETE CASCADE,
  enabled          BOOLEAN     NOT NULL DEFAULT TRUE,
  primary_slot     SMALLINT    NOT NULL DEFAULT 1 CHECK (primary_slot BETWEEN 1 AND 3),
  failover_enabled BOOLEAN     NOT NULL DEFAULT TRUE,
  -- v2 / §1.4 / §2.6-D / §3.1 / §11：默认 0 = 不读历史、不调用 ListHistory，
  -- 只带本次触发消息（产品隐私最小化选择，与密码学能力无关）。管理员可配 1..50。
  context_turns    INTEGER     NOT NULL DEFAULT 0  CHECK (context_turns BETWEEN 0 AND 50),
  timeout_ms       INTEGER     NOT NULL DEFAULT 30000 CHECK (timeout_ms BETWEEN 1000 AND 120000),
  rate_per_min     INTEGER     NOT NULL DEFAULT 10  CHECK (rate_per_min BETWEEN 1 AND 600),
  room_rate_per_min INTEGER    NOT NULL DEFAULT 20  CHECK (room_rate_per_min BETWEEN 1 AND 600),
  max_triggers     SMALLINT    NOT NULL DEFAULT 1  CHECK (max_triggers BETWEEN 1 AND 3),
  fallback_mode    TEXT        NOT NULL DEFAULT 'silent' CHECK (fallback_mode IN ('silent', 'message')),
  fallback_text    TEXT        NOT NULL DEFAULT '',
  created_at       TIMESTAMPTZ NOT NULL DEFAULT now(),
  updated_at       TIMESTAMPTZ NOT NULL DEFAULT now()
);

-- ── C. bot_settings（单行全局开关；D8 私聊开关默认关闭）──
CREATE TABLE IF NOT EXISTS bot_settings (
  id                  SMALLINT    PRIMARY KEY DEFAULT 1 CHECK (id = 1),
  enabled             BOOLEAN     NOT NULL DEFAULT TRUE,
  direct_chat_enabled BOOLEAN     NOT NULL DEFAULT FALSE,
  updated_at          TIMESTAMPTZ NOT NULL DEFAULT now()
);
-- 单行幂等 seed（仿 0004_im.sql:262-269 的 SeedPresetTerms）。
INSERT INTO bot_settings (id) VALUES (1) ON CONFLICT (id) DO NOTHING;

-- ── D. bot_model_slots（三份完整独立配置，互不覆盖；切换只改 profile 指针）──
CREATE TABLE IF NOT EXISTS bot_model_slots (
  bot_id               BIGINT      NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
  slot                 SMALLINT    NOT NULL CHECK (slot BETWEEN 1 AND 3),
  enabled              BOOLEAN     NOT NULL DEFAULT TRUE,
  protocol             TEXT        NOT NULL CHECK (protocol IN ('openai_chat', 'anthropic_messages', 'gemini_generate')),
  provider_key         TEXT        NOT NULL DEFAULT 'custom',
  base_url             TEXT        NOT NULL,
  model                TEXT        NOT NULL,
  api_key_cipher       BYTEA,
  api_key_last4        TEXT        NOT NULL DEFAULT '',
  api_key_version      SMALLINT    NOT NULL DEFAULT 1,
  headers_json_cipher  BYTEA,
  headers_key_version  SMALLINT    NOT NULL DEFAULT 1,
  temperature_present  BOOLEAN     NOT NULL DEFAULT FALSE,
  temperature          DOUBLE PRECISION,
  max_tokens           INTEGER,
  system_prompt        TEXT        NOT NULL DEFAULT '',
  stream               BOOLEAN     NOT NULL DEFAULT TRUE,
  timeout_ms           INTEGER,
  context_turns        INTEGER,
  created_at           TIMESTAMPTZ NOT NULL DEFAULT now(),
  updated_at           TIMESTAMPTZ NOT NULL DEFAULT now(),
  PRIMARY KEY (bot_id, slot)
);
CREATE INDEX IF NOT EXISTS bot_model_slots_enabled_idx
  ON bot_model_slots (bot_id) WHERE enabled;

-- ── E. bot_call_logs（只记标识符 / 槽位 / 分类 / 用量；🔴 绝不记正文 / thinking / Key / 响应体）──
CREATE TABLE IF NOT EXISTS bot_call_logs (
  id                 BIGINT      GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
  bot_id             BIGINT      REFERENCES accounts(id) ON DELETE SET NULL,
  conversation_key   TEXT        NOT NULL DEFAULT '',
  trigger_message_id TEXT        NOT NULL DEFAULT '',
  slot               SMALLINT    NOT NULL,
  failover_from      SMALLINT,
  attempt            SMALLINT    NOT NULL DEFAULT 0,
  http_status        INTEGER,
  error_class        TEXT        NOT NULL DEFAULT '',
  elapsed_ms         INTEGER     NOT NULL DEFAULT 0,
  prompt_tokens      INTEGER,
  completion_tokens  INTEGER,
  answer_runes       INTEGER     NOT NULL DEFAULT 0,
  outcome            TEXT        NOT NULL CHECK (outcome IN ('ok', 'failed', 'rate_limited', 'skipped')),
  created_at         TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS bot_call_logs_bot_idx ON bot_call_logs (bot_id, created_at DESC);
CREATE INDEX IF NOT EXISTS bot_call_logs_created_idx ON bot_call_logs (created_at DESC);

-- ── F. 整体重建 admin_audit_action_check（24 既有 + 12 新增 = 36 值）──
-- DROP 幂等；既有 24 值逐字保留（0016_audit_reset_password.sql:14-23 原文）。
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
    'bot_primary_switch','bot_global_toggle','bot_direct_toggle','bot_test_connection'
  ));
