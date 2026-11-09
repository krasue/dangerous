-- ═══════════════════ 0020_site_filing.sql · v0.21.0 ═══════════════════
-- 登录页备案信息（ICP 备案 + 公安联网备案），由管理员配置。
--
-- 为什么单独建表而不是塞进 bot_settings：
--   bot_settings 是「AI 机器人」的功能开关，语义完全不同；硬塞进去会让
--   一个为单行开关设计的表承担站点合规配置，后续谁也说不清哪个字段归谁。
--
-- 为什么必须能被**未登录**访客读到：
--   备案号按规定要展示在面向公众的页面（登录页就是最外层的那一页），
--   所以读取接口不能鉴权。表里因此只放「本来就要公开」的两串备案号，
--   不放任何内部标识、联系方式或统计信息。
--
-- 只新增 / 只重建 CHECK，不改写 0001–0019；幂等。

-- ── A. site_settings（单行，id 恒为 1）──
CREATE TABLE IF NOT EXISTS site_settings (
  id          SMALLINT    PRIMARY KEY DEFAULT 1 CHECK (id = 1),
  -- 展示用原文，形如「沪ICP备12345678号-1」。空串 = 未配置 = 前端不渲染该行。
  icp_text    TEXT        NOT NULL DEFAULT '',
  -- 展示用原文，形如「沪公网安备 31011502001234号」。
  police_text TEXT        NOT NULL DEFAULT '',
  -- 从 police_text 里抽出的纯数字备案号，拼公安查询链接用；抽不出则为空串。
  police_code TEXT        NOT NULL DEFAULT '',
  updated_by  BIGINT      REFERENCES accounts(id) ON DELETE SET NULL,
  updated_at  TIMESTAMPTZ NOT NULL DEFAULT now()
);

-- 单行幂等 seed（仿 0004_im.sql:262-269 / 0018_ai_bot.sql:C 段）。
INSERT INTO site_settings (id) VALUES (1) ON CONFLICT (id) DO NOTHING;

-- ── B. admin_audit_action_check：36 → 37 值 ──
-- 🔴 历史事故警示（0016 / 0018 都踩过）：新增 action 忘了同步 CHECK →
--    23514 → 接口 500，甚至「数据已改、响应报错」。这里一次性整体重建，
--    既有 36 值逐字保留（0018_ai_bot.sql:F 段原文），只追加 site_filing_update。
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
    'site_filing_update'
  ));
