-- ═══════════════ 0024_federation_peer_zero.sql · v0.23.3 ═══════════════
-- 放开 federation_peers.node_id 的「0 不是对端」限制。
--
-- 起因（真跑双节点才暴露，单节点部署永远不触发）：
--
--   0023 建表时写了
--       node_id SMALLINT PRIMARY KEY CHECK (node_id BETWEEN 1 AND 1023)
--   注释是「0 是自己，不可能出现在这里」。
--
--   那句注释是错的。0 是完全合法的节点号 —— **第一个部署的机器拿到的就是 0**。
--   于是 n1 想存「我拉到 n0 的哪儿了」时直接被这个 CHECK 拦下（23514），
--   SavePeerProgress 每轮都失败：
--
--     err="保存同步进度失败：记录对端进度 0: ERROR: new row for relation
--          \"federation_peers\" violates check constraint \"federation_peers_node_id_check\""
--
--   故障表现极具欺骗性：账号其实**每一轮都同步成功了**（跨节点登录、封禁传播
--   全都正常），只是游标永远是 0。于是每 10 秒把整份目录全量重拉一遍、
--   把所有远端行重写一遍，而管理界面上对端一直显示 never_synced。
--   在几十个账号的测试环境里只是白烧流量；换成几千人的真实社区，
--   就是自己对自己发动的定时 DoS，而且没有任何一条日志说「我在重复拉」。
--
-- 这条不是「放宽校验」，是修一个错误的前提。真正的边界是：
--   node_id 必须在 0..1023（0 也合法），自己不会被写进这张表这件事
--   由 SyncNow 的 planPeers 保证（跳过 self），不该由 CHECK 兼职。
--
-- 同源的另两处已在 v0.23.2 修掉：fedsync 的 `nodeID == 0 { continue }`、
-- DemoteMissingRemoteAccounts 的 `peerNode <= 0`。四处一字不改地抄了同一句话，
-- 说明错的不是某一行代码，而是「0 是哨兵值」这个口头共识。

ALTER TABLE federation_peers
  DROP CONSTRAINT IF EXISTS federation_peers_node_id_check;

-- 用 IF NOT EXISTS 式的写法保证可重放：ADD CONSTRAINT 没有 IF NOT EXISTS，
-- 所以先删后建，且新名字与旧名字不同 —— 迁移可能在任何中间状态被重跑
-- （applyOne 在事务里执行，但人工恢复时不一定）。
ALTER TABLE federation_peers
  DROP CONSTRAINT IF EXISTS federation_peers_node_id_range_chk;

ALTER TABLE federation_peers
  ADD CONSTRAINT federation_peers_node_id_range_chk
  CHECK (node_id BETWEEN 0 AND 1023);
