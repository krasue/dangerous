-- v0.13.1：admin_audit.action 放行 v0.13.0 新引入的三个值。
--
-- v0.13.0 里有两处写审计用了 CHECK 清单里没有的动作名，两笔事务都会被约束挡下：
--   · 「管理员重置登录密码」写 action='reset_password' → 接口 500，密码根本没被重置；
--   · 「设置/取消群管理员」走 RoomDissolveAudit，写 action='room_role_admin' /
--     'room_role_member' → 角色改成功了，但随后的审计失败会让接口返回 500
--     （数据已改、响应报错，比纯粹的失败更难排查）。
-- 这是「加功能时忘了同步枚举」的典型：编译期完全看不出来，只有真打一次接口才暴露。
--
-- 这里整体重建 CHECK（沿用 0004 的清单 + 新增三个值），DROP 幂等，重复执行安全。

ALTER TABLE admin_audit DROP CONSTRAINT IF EXISTS admin_audit_action_check;
ALTER TABLE admin_audit ADD CONSTRAINT admin_audit_action_check
  CHECK (action IN (
    'approve','reject','disable','enable','set_role',                                    -- 既有
    'soft_delete','restore','hard_delete',                                               -- 删除
    'mute','unmute',                                                                     -- 禁言
    'term_create','term_update','term_enable','term_disable','term_delete','term_import_preset',
    'message_view','image_view',                                                         -- 合规查看
    'room_dissolve','room_member_remove','room_transfer',                                 -- 房间治理(P1)
    'reset_password',                                                                    -- v0.13.1 忘记密码
    'room_role_admin','room_role_member'                                                 -- v0.13.1 群管理员
  ));
