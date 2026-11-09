-- ═══════════════ 0019_mentions_and_quote.sql · v0.20.0 ═══════════════
-- 群聊 @ 提及（结构化落库）与消息引用（只存被引用消息的对外 ID）。
-- 只新增、不改写 0001–0018；幂等（CREATE IF NOT EXISTS / ADD COLUMN IF NOT EXISTS /
-- CREATE INDEX IF NOT EXISTS）。无 UPDATE 回填、无破坏性改列（见 ROLLBACK.md 数据层约束）。
-- 风格对齐 0013_message_recall.sql（单列 ALTER + 幂等索引）与 0018_ai_bot.sql。
--
-- 🔴 隐私口径（与 0013 一致）：引用**只存 message_id**，不存原文快照。
-- 原消息被撤回时 0013 会把 content_cipher 覆写成「空串的密文」，读引用时二次解密
-- 得到的自然是空文本 → 引用块降级成「原消息已撤回」，与「撤回即彻底不留原文」一致。

-- ── A. message_mentions：谁在哪条消息里被 @ 了 ──
-- message_id 用对外 ID（msg_xxx），与 messages.message_id（UNIQUE）建外键：
--   · 撤回 = UPDATE 改密文、不删行 → 完全不受影响；
--   · 管理员硬删账号（accounts 级联删 messages）→ 提及行随之级联清理，正是期望行为；
--   · 没有游离行，也就不需要额外的孤儿清理任务。
CREATE TABLE IF NOT EXISTS message_mentions (
  message_id TEXT   NOT NULL REFERENCES messages(message_id) ON DELETE CASCADE,
  account_id BIGINT NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
  created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  PRIMARY KEY (message_id, account_id)
);

-- 「我被 @ 的未读」按 account_id 反查：联合主键的前缀是 message_id，
-- 单独按 account_id 过滤需要这条独立索引，否则会话列表的子查询会退化成全表扫描。
CREATE INDEX IF NOT EXISTS message_mentions_account_idx
  ON message_mentions (account_id);

-- ── B. messages.quoted_message_id：引用只存 ID ──
-- 无外键：引用关系是「展示用的弱引用」，原消息若被清理，读侧查不到就降级为空引用块，
-- 不能让一条历史引用挡住硬删流程（硬删 = 数据层真实删除，必须畅通）。
ALTER TABLE messages ADD COLUMN IF NOT EXISTS quoted_message_id TEXT;

-- 部分索引：绝大多数消息不带引用，NULL 不进索引，几乎零成本。
CREATE INDEX IF NOT EXISTS messages_quoted_idx
  ON messages (quoted_message_id)
  WHERE quoted_message_id IS NOT NULL;
