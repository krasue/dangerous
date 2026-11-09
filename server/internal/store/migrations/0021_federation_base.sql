-- ═══════════════════ 0021_federation_base.sql · v0.22.0 ═══════════════════
-- 多节点联邦的基座：节点身份、信任域、全局 ID 预留、清单表。
--
-- 为什么 P0 就要做（而不是等 P1 有跨节点数据再做）：
--   迁移一旦有了跨节点副本，改主键起点与唯一索引就要停机重写数据。
--   现在做，现有数据一行都不用动 —— 所有改动都是「加列 / 加索引 / 加表」。
--
-- 本文件在事务里执行（server/internal/store/store.go:applyOne），
-- 因此**不写 BEGIN/COMMIT**。
--
-- 🔴 序列起点位移**不在本文件**：setval() 不随事务回滚，而
--    ALTER SEQUENCE RESTART 重复执行会把已涨上去的序列拉回起点造成主键冲突。
--    该逻辑放在 Go 启动流程 store.EnsureGlobalIDBase（带 last<base 守卫，幂等）。

-- ── A. node_config：本节点身份（单行）──
-- 不 seed 数据：node_id 来自 server.env 的 DANGEROUS_NODE_ID，由启动流程 upsert。
-- 迁移文件读不到环境变量，硬编码 0 会把「配错了」伪装成「配对了」。
CREATE TABLE IF NOT EXISTS node_config (
  id          SMALLINT    PRIMARY KEY DEFAULT 1 CHECK (id = 1),
  -- 10 位节点号：newID = node_id<<43 | local_seq，正好落在 JS 安全整数内。
  node_id     SMALLINT    NOT NULL CHECK (node_id BETWEEN 0 AND 1023),
  node_name   TEXT        NOT NULL DEFAULT '',
  -- 信任域：同一主人掌控的节点集合。跨 realm 只互通消息，不共享任何凭证。
  realm       TEXT        NOT NULL DEFAULT 'main'
                          CHECK (realm ~ '^[a-z0-9][a-z0-9_-]{0,31}$'),
  -- owner = 自己的机器（全量目录复制、role 全效）
  -- guest = 别人的机器（只拿公开路由、只能用 ticket 登录）
  realm_mode  TEXT        NOT NULL DEFAULT 'owner'
                          CHECK (realm_mode IN ('owner', 'guest')),
  roles       TEXT[]      NOT NULL DEFAULT '{relay}',
  -- 本节点对外可达基址（写进 manifest）。空 = 还没配，manifest 里标 unreachable。
  api_base    TEXT        NOT NULL DEFAULT '',
  -- ed25519 公钥（base64，32 字节）。私钥只存本机 600 文件，绝不入库。
  pubkey      TEXT        NOT NULL DEFAULT '',
  -- 准入开关：false = 不再接受新登录，已有用户不掉线（P3 用它做节点排空）。
  accept_new  BOOLEAN     NOT NULL DEFAULT TRUE,
  created_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
  updated_at  TIMESTAMPTZ NOT NULL DEFAULT now()
);

-- ── B. accounts 增加归属 ──
-- home_node ：账号的归属节点，决定「谁是这条账号的权威」。
--             0 = 本节点；迁移前的账号全部落在这里。
-- home_realm：归属信任域。冗余存一份：判定跨 realm 时不必每次 join node_config，
--             而且 node_config 换 realm 不应改变历史账号的归属。
ALTER TABLE accounts ADD COLUMN IF NOT EXISTS home_node  SMALLINT NOT NULL DEFAULT 0;
ALTER TABLE accounts ADD COLUMN IF NOT EXISTS home_realm TEXT     NOT NULL DEFAULT 'main';

-- ── C. 用户名唯一性收敛到 realm ──
-- 🔴 这是 P0 里唯一「替换既有约束」的改动，必须理解清楚：
--   原索引 accounts_username_norm_uq 是**全表唯一**。开放联邦后，朋友的节点
--   创建一个与你同名的账号，目录复制时必撞 23505，而 PostgreSQL 报的是
--   「duplicate key value violates unique constraint」，从这一行日志几乎看不出
--   是「跨 realm 重名」——会表现为「这个节点永远同步不上」。
--   收敛到 (home_realm, username_norm) 后：同 realm 内仍唯一，跨 realm 允许重名。
--   现有数据 home_realm 全是 'main'，所以这一步在 P0 是**零语义变化**。
DROP INDEX IF EXISTS accounts_username_norm_uq;
CREATE UNIQUE INDEX IF NOT EXISTS accounts_realm_username_uq
  ON accounts (home_realm, username_norm);

-- 登录 / 注册查重都按 (realm, norm) 走，补一个覆盖索引。
CREATE INDEX IF NOT EXISTS accounts_realm_status_idx
  ON accounts (home_realm, account_status) WHERE deleted_at IS NULL;

-- ── D. 联邦清单 ──
-- 只存「已签名的那一份」。rev 单调递增，客户端据此判新旧（防降级攻击：
-- 拿一份旧清单把已移除的节点「复活」）。
CREATE TABLE IF NOT EXISTS federation_manifest (
  rev        BIGINT      PRIMARY KEY CHECK (rev > 0),
  body       JSONB       NOT NULL,
  issued_by  TEXT        NOT NULL,
  signature  TEXT        NOT NULL,
  issued_at  TIMESTAMPTZ NOT NULL DEFAULT now()
);

-- ── E. 审计白名单 37 → 49 ──
-- 🔴 这个项目已因漏改 CHECK 出过两次事故（0016、0018）：
--    23514 → 事务内整体回滚 → 接口 500 且什么都没做（或者更糟：做了事但报错）。
--    联邦会新增一批动作，这里一次性加全，不要分批。
ALTER TABLE admin_audit DROP CONSTRAINT IF EXISTS admin_audit_action_check;
ALTER TABLE admin_audit ADD CONSTRAINT admin_audit_action_check CHECK (action IN (
  -- 既有 37 值，逐字保留（0018 F 段 + 0020 site_filing_update）
  'approve','reject','disable','enable','set_role',
  'soft_delete','restore','hard_delete',
  'mute','unmute',
  'term_create','term_update','term_enable','term_disable','term_delete','term_import_preset',
  'message_view','image_view',
  'room_dissolve','room_member_remove','room_transfer',
  'reset_password','room_role_admin','room_role_member',
  'bot_create','bot_update','bot_delete',
  'bot_enable','bot_disable',
  'bot_slot_upsert','bot_slot_delete','bot_slot_clear_key',
  'bot_primary_switch','bot_global_toggle','bot_direct_toggle','bot_test_connection',
  'site_filing_update',
  -- v0.22.0 新增 12 值（联邦）
  'node_add','node_update','node_remove','node_revoke',
  'manifest_publish','manifest_reject',
  'federation_peer_add','federation_peer_remove',
  'federation_force_sync','federation_replay_event',
  'ticket_revoke','node_drain'
));
