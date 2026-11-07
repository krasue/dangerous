-- v0.9.3：注册改造。
-- ① 手机号由「必填 + 唯一」改为「选填 + 可重复」：同一手机号允许多个账号，
--    常见场景是家人共用一个微信手机号，或申请者暂不想留号码。
-- ② 新增注册申请留言 apply_note：审批时让管理员知道「这个人是谁」。
-- 只新增 / 放宽约束，不改写 0001–0008（ROLLBACK.md 数据层约束）。幂等。

-- 手机号密文列改为可空（未填手机号时存 NULL，而不是空 bytea）。
ALTER TABLE accounts ALTER COLUMN phone_cipher DROP NOT NULL;

-- 注册申请留言：默认空串，避免历史行出现 NULL 参与前端渲染。
ALTER TABLE accounts ADD COLUMN IF NOT EXISTS apply_note TEXT NOT NULL DEFAULT '';

-- 查重键不再唯一：手机号可重复注册。改成普通部分索引，
-- 保证「按手机号找人」仍是索引等值查询（SearchByPhoneHash 走这里）。
DROP INDEX IF EXISTS accounts_phone_hash_uq;
CREATE INDEX IF NOT EXISTS accounts_phone_hash_idx
    ON accounts (phone_hash) WHERE phone_hash IS NOT NULL;

-- 留言长度上限与接口层（200 rune）保持一致；ADD CONSTRAINT 无 IF NOT EXISTS，
-- 用 pg_constraint 判存保证重跑安全。
DO $$
BEGIN
    IF NOT EXISTS (
        SELECT 1 FROM pg_constraint WHERE conname = 'accounts_apply_note_len'
    ) THEN
        ALTER TABLE accounts
            ADD CONSTRAINT accounts_apply_note_len CHECK (char_length(apply_note) <= 200);
    END IF;
END $$;
