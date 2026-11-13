-- ═══════════════ 0038_version_announcements.sql · v0.44.0 ═══════════════
-- 发版播报留痕：每次发布新版本，向全体 Web Push 订阅者推一条「新版已发布」。
--
-- 为什么需要一张表：播报是**启动时自动触发**的动作。没有留痕，同一个版本
-- 每重启一次就把全站订阅者再骚扰一遍，而且「这一版到底播过没有」无从判断。
-- 这张表的唯一职责就是回答那个问题：version 是主键，行存在 = 这一版播过了。
--
-- 🔴 抢占必须压进一条语句：
--      INSERT ... ON CONFLICT DO NOTHING RETURNING version
--    返回一行 = 我抢到了，由我播报；零行 = 别人已经播过，静默跳过。
--    不要写成「先 SELECT 再 INSERT」：并发下两个进程必然都读到「没有」，
--    于是两边各播一次 —— 用户在锁屏上看到两条一模一样的通知。
--    也正因为判重与抢占在同一条语句里，这里不需要 advisory lock。
--
-- ⚠️ 已知局限（不要被这张表骗了）：它只能去重**共享同一个数据库**的进程。
--    本项目 n0 / n1 各用各的 PG 集群（见 deploy/fed-test-n1.md：「节点之间
--    除了 HTTP 什么都不共享」），所以跨节点去重实际不生效 —— 但两边的
--    订阅者本来也是各存各的，同一个用户连续收到两条的前提是他在这两个
--    节点上都开过推送。详见 internal/push/announce.go 顶部注释。
--
-- 为什么记 recipients：播报完才知道发出去多少条。事后核对「用户说没收到」
-- 时，这一列能立刻区分「当时一条都没发」和「发了但他设备没收到」。

CREATE TABLE IF NOT EXISTS version_announcements (
  version      text        PRIMARY KEY,
  announced_at timestamptz NOT NULL DEFAULT now(),
  -- 最后一次播报的成功条数（手动重推会覆盖成那次的值）。
  recipients   integer     NOT NULL DEFAULT 0,
  CONSTRAINT version_announcements_version_len_check
    CHECK (char_length(version) BETWEEN 1 AND 64),
  CONSTRAINT version_announcements_recipients_check
    CHECK (recipients >= 0)
);

-- ── admin_audit.action 白名单：53 → 54 值 ──
-- 🔴 这是本项目最贵的坑（0004 建，0016/0018/0020/0021/0032/0033 各扩一次）：
--    新增任何 InsertAudit 的动作名都必须同步加进这里，否则 23514 →
--    事务内整体回滚 → 接口 500 且什么都没做；事务外则「做了事但报错」。
--    更坏的是它只在真库上暴露，fake DB 的单测不校验 CHECK。
--
-- 本次新增一个值：
--   version_announce —— 管理员手动触发一次发版播报（POST /api/v1/admin/announce-version）
--
-- 其余 53 个值逐字保留（0033 的最终形态，0035/0036 未改动本白名单），
-- 一个都不能漏。改这里之后务必跑 internal/httpapi 的
-- TestMigration0038AuditWhitelistKeepsAllPreviousValues。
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
  'node_add','node_update','node_remove','node_revoke',
  'manifest_publish','manifest_reject',
  'federation_peer_add','federation_peer_remove',
  'federation_force_sync','federation_replay_event',
  'ticket_revoke','node_drain',
  'node_demote_admins','message_backfill',
  'article_takedown','article_restore',
  -- v0.44.0
  'version_announce'
));
