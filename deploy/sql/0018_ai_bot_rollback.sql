-- ═══════════════════ 0018_ai_bot.sql 逆序回退脚本 · v0.19.0 ═══════════════════
-- 用途：把 0018 引入的对象与列全部还原到 v0.18.4 基线。
-- 本脚本是「人工应急回退」用，不由 store.Migrate 自动执行（迁移只增不改）。
-- 🔴 执行前提：先停服；schema_migrations 中 0018 记录按 ROLLBACK.md 路径 B
--    由 DBA 整体切回 releases/PREVIOUS 快照处理，本脚本只负责 DDL 层还原。
-- 顺序：先删表 → 再删 accounts 加列 → 最后把审计 CHECK 还原为原有 24 值。
-- 幂等：全部 IF EXISTS / IF NOT EXISTS，重复执行安全。

-- ── 1. 删调用日志 / 槽位 / 配置 / 全局设置（依赖顺序：先子后父）──
DROP TABLE IF EXISTS bot_call_logs;
DROP TABLE IF EXISTS bot_model_slots;
DROP TABLE IF EXISTS bot_profiles;
DROP TABLE IF EXISTS bot_settings;

-- 显式清理可能残留的索引（DROP TABLE 已级联删除，这里兜底防手工建过的对象）。
DROP INDEX IF EXISTS bot_call_logs_bot_idx;
DROP INDEX IF EXISTS bot_call_logs_created_idx;
DROP INDEX IF EXISTS bot_model_slots_enabled_idx;
DROP INDEX IF EXISTS accounts_kind_active_idx;

-- ── 2. accounts 去掉 account_kind 列与约束 ──
ALTER TABLE accounts DROP CONSTRAINT IF EXISTS accounts_account_kind_check;
ALTER TABLE accounts DROP COLUMN IF EXISTS account_kind;

-- ── 3. admin_audit_action_check 还原为 0016 的 24 值白名单 ──
-- 逐字照抄 0016_audit_reset_password.sql:14-23，不改任何既有值。
ALTER TABLE admin_audit DROP CONSTRAINT IF EXISTS admin_audit_action_check;
ALTER TABLE admin_audit ADD CONSTRAINT admin_audit_action_check
  CHECK (action IN (
    'approve','reject','disable','enable','set_role',
    'soft_delete','restore','hard_delete',
    'mute','unmute',
    'term_create','term_update','term_enable','term_disable','term_delete','term_import_preset',
    'message_view','image_view',
    'room_dissolve','room_member_remove','room_transfer',
    'reset_password','room_role_admin','room_role_member'
  ));

-- ── 4. schema_migrations 中 0018 的版本记录（按 ROLLBACK.md 路径 B 由 DBA 处理）──
-- 若仅做 DDL 级演练而非整体切快照，可手工执行（生产务必先备份）：
-- DELETE FROM schema_migrations WHERE version = '0018_ai_bot.sql';
