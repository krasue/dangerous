-- v0.2.0：账号主表，v1.2 数据模型的第一块。
-- 由 server/internal/store.Migrate 在启动时以事务方式执行，请勿手工重复执行。
-- 后续迭代只新增 0002_*.sql，不得改写本文件（见 ROLLBACK.md 数据层约束）。

CREATE TABLE IF NOT EXISTS accounts (
    id             BIGSERIAL   PRIMARY KEY,
    username       TEXT        NOT NULL,
    -- R15：唯一性与敏感词校验都基于归一化值，先归一化再落库 / 校验。
    username_norm  TEXT        NOT NULL,
    -- Argon2id 编码串；明文口令绝不入库。
    password_hash  TEXT        NOT NULL,
    -- v1.2：必填手机号，服务端可解密的密文列。
    phone_cipher   BYTEA       NOT NULL,
    -- D22：昵称不加密。
    nickname       TEXT        NOT NULL DEFAULT '',
    gender         SMALLINT    CHECK (gender IN (0, 1, 2)),
    -- 头像 / 图片密文存对象存储，库里只放对象键；TTL 30 天由对象存储侧清理。
    avatar_object  TEXT,
    -- 注册需管理员批准：pending → active / rejected，active 可被 disabled。
    account_status TEXT        NOT NULL DEFAULT 'pending'
                   CHECK (account_status IN ('pending', 'active', 'rejected', 'disabled')),
    created_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at     TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE UNIQUE INDEX IF NOT EXISTS accounts_username_norm_uq
    ON accounts (username_norm);
