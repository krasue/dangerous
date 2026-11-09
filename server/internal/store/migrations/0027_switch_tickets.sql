-- 0027：跨节点会话交接票据的「已兑换」台账（v0.25.0 / P3）
--
-- 只做一件事：让 jti 一次性。签发票据不需要落库（签名自证），
-- 但兑换过的 jti 必须留痕，否则同一张票可以在 60 秒内被兑换无限次。
--
-- 为什么不做「票据主表」：票据的权威来源是签发方的私钥，不是这张表。
-- 表里只记「谁什么时候用掉了哪张票」，行数 = 切换次数，而不是票据数。
--
-- 🔴 from_node / to_node 的 CHECK 必须含 0：n0 是合法节点号，
--    把它当哨兵已经在本项目埋过五次 bug（见 topics/federation.md）。

CREATE TABLE IF NOT EXISTS switch_ticket_uses (
    jti         text        PRIMARY KEY,
    account_id  bigint      NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
    from_node   smallint    NOT NULL CHECK (from_node BETWEEN 0 AND 1023),
    to_node     smallint    NOT NULL CHECK (to_node   BETWEEN 0 AND 1023),
    used_at     timestamptz NOT NULL DEFAULT now()
);

-- 清理用：按时间倒序删旧行（票据 60 秒有效，这张表的行只是「防重放窗口」的痕迹）。
CREATE INDEX IF NOT EXISTS switch_ticket_uses_used_at_idx
    ON switch_ticket_uses (used_at);
