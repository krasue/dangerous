-- ═══════════════════ 0032_fed_admin_actions.sql · v0.32.0 ═══════════════════
-- P5「加入联邦即降级 + 历史补推」引入两个新的审计动作。
--
-- 🔴 这条白名单是本项目最贵的坑之一（0004 建、0016/0020/0021 各扩一次）：
--    新增任何 InsertAudit 的动作名都必须同步加进来，否则 23514 →
--    事务内整体回滚 → 接口 500 且什么都没做；事务外则是「做了事但报错」。
--    更坏的是它只在真库上暴露，fake DB 的单测不校验 CHECK。
--
-- 两个动作：
--   node_demote_admins —— 让某台邻居把它的管理员降级（加入时自动一次，也可手动重试）
--   message_backfill   —— 把本节点原创的历史消息补推给所有邻居
--
-- 其余值逐字保留，一个都不能漏。
ALTER TABLE admin_audit DROP CONSTRAINT IF EXISTS admin_audit_action_check;
ALTER TABLE admin_audit ADD CONSTRAINT admin_audit_action_check CHECK (action IN (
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
  -- v0.22.0 起（联邦）
  'node_add','node_update','node_remove','node_revoke',
  'manifest_publish','manifest_reject',
  'federation_peer_add','federation_peer_remove',
  'federation_force_sync','federation_replay_event',
  'ticket_revoke','node_drain',
  -- v0.32.0
  'node_demote_admins','message_backfill'
));
