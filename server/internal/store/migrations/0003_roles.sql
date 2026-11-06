-- v0.4.0：角色体系（admin / approver / user）。
--   admin     —— 全部权限：审批注册 + 用户角色管理（可设管理员/审批员）
--   approver  —— 仅可审批注册（approve/reject），不可管理角色
--   user      —— 普通成员
-- 只新增、不改写已发布迁移（ROLLBACK.md 数据层约束）。幂等。

ALTER TABLE accounts
    ADD COLUMN IF NOT EXISTS role TEXT NOT NULL DEFAULT 'user';

-- 把既有管理员标记迁移到 role。is_admin 列保留（废弃），代码改读 role。
UPDATE accounts SET role = 'admin' WHERE is_admin = TRUE;

-- 约束：先迁移数据再加 CHECK，避免已有行违规。
ALTER TABLE accounts DROP CONSTRAINT IF EXISTS accounts_role_check;
ALTER TABLE accounts ADD CONSTRAINT accounts_role_check
    CHECK (role IN ('admin', 'approver', 'user'));

-- 扩展 admin_audit.action，支持 set_role（角色变更留痕）。
ALTER TABLE admin_audit DROP CONSTRAINT IF EXISTS admin_audit_action_check;
ALTER TABLE admin_audit ADD CONSTRAINT admin_audit_action_check
    CHECK (action IN ('approve', 'reject', 'disable', 'enable', 'set_role'));
