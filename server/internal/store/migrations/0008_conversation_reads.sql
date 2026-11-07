-- 0008：会话已读标记（把「未读」从投递语义改成阅读语义）。
--
-- 起因（用户 2026-11-07）：
--   「微信界面显示信息条数，阅读应该消失」——旧实现的未读数来自
--   message_deliveries.delivered_at IS NULL，也就是「还没 ACK 到设备」。
--   于是有两个明显的坏行为：
--     1) 进会话只 ACK 了首屏 50 条，超过 50 条未读的会话永远清不掉角标；
--     2) ACK 走 WS 异步，进会话后立刻重拉列表经常拿回旧值，角标"消了又回来"。
--   真正该记的是「我看到哪儿了」，所以单开一张读标记表。
--
-- 回滚：本迁移只新建表并回填，旧代码完全不读它；回滚代码后未读数退回旧口径，
--       表留着不影响任何写入路径。

CREATE TABLE IF NOT EXISTS conversation_reads (
  account_id           BIGINT      NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
  conversation_key     TEXT        NOT NULL,   -- d:<小>:<大> 或 r:<room_id>，与 messages.conversation_key 同构
  last_read_message_id BIGINT      NOT NULL DEFAULT 0,  -- 已读到 messages.id（含）；0 = 一条没读
  updated_at           TIMESTAMPTZ NOT NULL DEFAULT now(),
  PRIMARY KEY (account_id, conversation_key),
  CHECK (char_length(conversation_key) BETWEEN 3 AND 64)
);

-- 回填：旧口径下「已投递」即视为已读。
-- 不回填的话上线瞬间每个历史会话都会把全部旧消息算成未读（几千条角标），
-- 这是比原 bug 更严重的假象。
INSERT INTO conversation_reads (account_id, conversation_key, last_read_message_id)
SELECT d.account_id, m.conversation_key, MAX(m.id)
  FROM message_deliveries d
  JOIN messages m ON m.id = d.message_id
 WHERE d.delivered_at IS NOT NULL
 GROUP BY d.account_id, m.conversation_key
ON CONFLICT (account_id, conversation_key) DO NOTHING;
