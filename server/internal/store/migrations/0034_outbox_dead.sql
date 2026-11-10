-- ═══════════════════ 0034_outbox_dead.sql · v0.33.1 ═══════════════════
-- 出站队列的第三种终态：**判死**。
--
-- 之前只有两种状态：
--   done_at IS NULL     → 还在等派发
--   done_at IS NOT NULL → 发完了
--
-- 而「对端明确拒绝」这一类（400/403/409：unknown_peer / not_friend /
-- bad_message / room_dissolved…）在派发器里只被降级成「5 分钟后再试一次」。
-- 于是一条**永远不可能送到**的消息会每 5 分钟重试一次、永不离开队列。
-- 两个后果，第二个更坏：
--   1. 队列只涨不跌，每 5 分钟对同一批死行发 N 次请求、每次都被同一句话拒绝；
--   2. 运维面板上的「积压」里混着一堆早已死亡的行，真正的积压反而看不出来
--      —— 告警天天响，人就开始忽略告警。
-- 实测（v0.32.0 上线后第一次跑 qa-v029）：n0 上 92 行全部是
-- `409 {"code":"unknown_peer"}`，attempts=10，next_attempt_at 一直在往后滚。
-- 成因是 v0.32.0 起消息**广播给所有邻居**，而两台 n0 用户之间的私聊
-- 投到 n1 时，n1 会（正确地）回答「接收者不属于本节点」。广播是对的
-- （要做到「换一台登录也看到全部」），拒绝也是对的（n1 不该替别人的私聊
-- 做主）；错的是**被拒绝之后不肯认账**。
--
-- 现在把判死做成显式的第三态：
--   dead_at IS NULL     → 还有救（会重试）
--   dead_at IS NOT NULL → 对端拒绝过、不再派发；同时置 done_at，
--                         这样所有既有的 `WHERE done_at IS NULL` 查询
--                         （ListDueOutbox / CountPendingOutbox）不用改一行。
--                         last_error 保留原始报文，追查时能回答「为什么死」。
--
-- 判死 ≠ 遗忘：v0.32.1 的补推（BackfillMessageOutbox）会把 done_at 打回 NULL，
-- 那里必须**同时**清 dead_at，否则一条行会同时是「待发」和「判死」，
-- 两种状态互相打架 —— 正是这版要消灭的那类含糊。
ALTER TABLE federation_outbox ADD COLUMN IF NOT EXISTS dead_at TIMESTAMPTZ;

COMMENT ON COLUMN federation_outbox.dead_at IS
  '判死时刻：对端明确拒绝（4xx 且不可重试），不再派发。与 done_at 同时置位，靠本列区分「送达」与「判死」。';

-- 回填：把历史上已经被 4xx 拒绝过的行一次清掉。
-- 只认「返回 4xx」这一种形状：5xx（对端在重启）、401（时钟漂移）、
-- 网络错误、目标不在清单里，都还有救，一律不动。
UPDATE federation_outbox
   SET done_at = now(), dead_at = now(), updated_at = now()
 WHERE done_at IS NULL
   AND (last_error LIKE '%返回 400:%'
     OR last_error LIKE '%返回 403:%'
     OR last_error LIKE '%返回 409:%');
