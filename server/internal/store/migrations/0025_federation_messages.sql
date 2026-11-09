-- ═══════════════ 0025_federation_messages.sql · v0.24.0 ═══════════════
-- P2：跨节点消息互通的地基。两件事：
--   A. messages.origin_node —— 这条消息是从哪个节点收到的
--   B. federation_outbox   —— 待发给对端的出站队列
--
-- 本文件在事务里执行（store.go 的 applyOne），不写 BEGIN/COMMIT。

-- ── A. 消息来源节点 ──
-- NULL  = 本节点自己产生的（本地用户发的、系统消息、P2 之前的历史行）
-- nX    = 从节点 X 收到并落库的
--
-- 为什么必须有这一列：**防回环**。A 节点把消息发给 B 之后，B 若再按
-- 「清单里的其他对端」扇出一遍，就会把 A 自己发的消息送回 A（以及继续
-- 往后扩散）。有了来源就直接判「origin_node 非空 ⇒ 永不二次转发」，
-- 比在消息体里塞 TTL / 跳数要可靠 —— 跳数忘了减一就成环，而这列不可能算错。
--
-- 另外它也让「这条是谁家发的」在 SQL 里可查：出问题时不用靠 message_id 猜。
ALTER TABLE messages ADD COLUMN IF NOT EXISTS origin_node SMALLINT;

-- 只给非空行建部分索引：绝大多数行是本地产生的，不占索引空间。
CREATE INDEX IF NOT EXISTS messages_origin_node_idx
  ON messages (origin_node) WHERE origin_node IS NOT NULL;

-- ── B. 出站队列 ──
-- 语义：一条 (target_node, kind, message_id) 一行，成功后写 done_at，不删行
-- （留痕：能回答「这条到底发出去没有」）。
--
-- 🔴 这里**不存消息正文，也不存密文**。
-- 正文在源节点是「本机 KEK 加密的密文」，派发时才解开、通过 TLS 明文发给对端。
-- 若把明文（或可解的密文副本）写进 outbox，等于在库里多留一份正文 ——
-- 直接违背「DB dump 搜不到明文」这条从 v0.9 起就没破过的承诺。
-- 所以 outbox 只存引用，派发时按 message_id 现读现解现发。
--
-- 代价是重试要重新读一次 messages：这是对的取舍。出站队列是「待办」，
-- 不是「数据副本」；把它当副本用，就再也说不清库里到底有几份正文。
CREATE TABLE IF NOT EXISTS federation_outbox (
  id               BIGSERIAL   PRIMARY KEY,
  -- 目标节点号（0..1023；0 是合法节点号，见迁移 0024 的说明）
  target_node      SMALLINT    NOT NULL CHECK (target_node BETWEEN 0 AND 1023),
  -- message        : 投递一条私聊消息
  -- recall         : 撤回对端的那条副本
  -- friend_event   : 好友申请 / 同意 / 拒绝 / 撤销 / 解除（v0.24.0 下半场）
  kind             TEXT        NOT NULL CHECK (kind IN ('message', 'recall', 'friend_event')),
  -- 消息类 = 要投递的消息 id；好友事件类 = 本条事件的去重键（fe_…）。
  -- 之所以复用这一列：唯一索引就建在 (target_node, kind, message_id) 上，
  -- 而好友事件同样需要「同一件事不要重复排队」这个语义。
  message_id       TEXT        NOT NULL,
  conversation_key TEXT        NOT NULL DEFAULT '',
  -- payload 只有 friend_event 用：事件的 JSON 体。
  --
  -- 🔴 为什么不复用 messages 表：好友申请不是消息，它没有正文、没有会话、
  -- 也不该出现在任何人的聊天记录里。硬塞进 messages 会让「查会话历史」
  -- 多出一个要永远过滤的分支，而那个分支一旦漏了就是隐私问题。
  -- payload 里只有 (action, from_id, to_id, note) —— note 是用户写的申请留言，
  -- 本来就是给对方看的一句话，不是聊天正文。
  payload          TEXT        NOT NULL DEFAULT '',
  attempts         INT         NOT NULL DEFAULT 0,
  -- 下一次可以尝试的时间。退避靠它，不靠 sleep。
  next_attempt_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
  last_error       TEXT        NOT NULL DEFAULT '',
  done_at          TIMESTAMPTZ,
  created_at       TIMESTAMPTZ NOT NULL DEFAULT now(),
  updated_at       TIMESTAMPTZ NOT NULL DEFAULT now()
);

-- 同一目标、同一动作、同一条消息只排一次队：重试是「改这一行」而不是「再插一行」。
-- 少了这个索引，一次网络抖动 + 一次重发就会让对端收到两条（虽然它按 message_id
-- 幂等，但队列会长出永远清不完的重复行）。
--
-- 好友事件也走这个索引：每条事件入队时生成自己的 fe_… 键，
-- 于是「同一次申请只排一次队」和「两次不同的申请各排一次」都成立。
CREATE UNIQUE INDEX IF NOT EXISTS federation_outbox_uq
  ON federation_outbox (target_node, kind, message_id);

-- 派发只扫「未完成且已到时间」的行。部分索引让扫描量与积压量成正比，
-- 而不是与历史总量成正比 —— 跑了半年之后这张表会有几十万行 done_at。
CREATE INDEX IF NOT EXISTS federation_outbox_due_idx
  ON federation_outbox (next_attempt_at) WHERE done_at IS NULL;
