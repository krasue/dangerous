-- v0.3.0：认证与审批闭环。
-- 只新增、不改写 0001（ROLLBACK.md 数据层约束）。幂等，服务启动时由 Migrate 执行。

-- 账号补列：手机号查重哈希、管理员标记、首登改密标记、审批留痕、最近活跃。
ALTER TABLE accounts
    ADD COLUMN IF NOT EXISTS phone_hash BYTEA,
    ADD COLUMN IF NOT EXISTS is_admin BOOLEAN NOT NULL DEFAULT FALSE,
    ADD COLUMN IF NOT EXISTS must_change_password BOOLEAN NOT NULL DEFAULT FALSE,
    ADD COLUMN IF NOT EXISTS approved_at TIMESTAMPTZ,
    ADD COLUMN IF NOT EXISTS approved_by BIGINT REFERENCES accounts(id),
    ADD COLUMN IF NOT EXISTS last_seen_at TIMESTAMPTZ;

-- 手机号唯一（HMAC-SHA256 不可逆推），部分索引避免 NULL 冲突。
CREATE UNIQUE INDEX IF NOT EXISTS accounts_phone_hash_uq
    ON accounts (phone_hash) WHERE phone_hash IS NOT NULL;

-- 会话表：token 只存 SHA-256 摘要，明文不落库。
CREATE TABLE IF NOT EXISTS sessions (
    id         BIGSERIAL PRIMARY KEY,
    account_id BIGINT NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
    token_hash BYTEA NOT NULL UNIQUE,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    expires_at TIMESTAMPTZ NOT NULL
);
CREATE INDEX IF NOT EXISTS sessions_account_idx ON sessions (account_id);

-- 敏感词库（R15 扩展字段 rule_type / scope）。
CREATE TABLE IF NOT EXISTS sensitive_words (
    id          BIGSERIAL PRIMARY KEY,
    term        TEXT NOT NULL,
    replacement TEXT NOT NULL DEFAULT '***',
    rule_type   TEXT NOT NULL DEFAULT 'replace' CHECK (rule_type IN ('replace', 'reject')),
    scope       TEXT NOT NULL DEFAULT 'message' CHECK (scope IN ('username', 'message', 'both')),
    enabled     BOOLEAN NOT NULL DEFAULT TRUE,
    created_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at  TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE UNIQUE INDEX IF NOT EXISTS sensitive_words_term_uq
    ON sensitive_words (term, rule_type, scope);

-- 审批审计留痕（R10）。
CREATE TABLE IF NOT EXISTS admin_audit (
    id         BIGSERIAL PRIMARY KEY,
    admin_id   BIGINT NOT NULL REFERENCES accounts(id),
    target_id  BIGINT NOT NULL REFERENCES accounts(id),
    action     TEXT NOT NULL CHECK (action IN ('approve', 'reject', 'disable', 'enable')),
    note       TEXT NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
