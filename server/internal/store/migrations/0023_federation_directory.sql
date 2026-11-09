-- ═══════════════════ 0023_federation_directory.sql · v0.23.0 ═══════════════════
-- P1 目录同步：让「在 A 注册的号能在 Pi 登录」。
--
-- 三件事：
--   A. accounts.fed_seq —— 目录变更序号（对端按它增量拉取）
--   B. federation_peers —— 每个对端的同步进度（游标 / 摘要 / 失败计数）
--   C. 索引 —— 目录查询是「取本节点自己的、比游标新的」这一种形态
--
-- 本文件在事务里执行（store.go 的 applyOne），不写 BEGIN/COMMIT。

-- ── A. 目录变更序号 ──
-- 为什么不用 updated_at 当游标：它不可靠。
--   ① 有写路径漏了它（bot/store.go 软删机器人就只写 deleted_at）；
--   ② last_seen_at 是高频写，若也算变更，每次心跳都会让所有对端全量重拉。
-- 用一个由**触发器**维护的单调序列，才能保证「任何目录相关改动都涨、心跳不涨」。
-- 这比在 12 个写路径上逐个补 SET 更可靠 —— 加漏一处就是「某些改动永远同步不出去」，
-- 而那种故障表现为「对端就是看不到这个人」，几乎无法从日志倒查。
CREATE SEQUENCE IF NOT EXISTS accounts_fed_seq;

ALTER TABLE accounts ADD COLUMN IF NOT EXISTS fed_seq BIGINT NOT NULL DEFAULT 0;

-- 存量账号必须补号，否则它永远落在「游标 0 之后」的空档里，对端一条都拉不到。
UPDATE accounts SET fed_seq = nextval('accounts_fed_seq') WHERE fed_seq = 0;

CREATE OR REPLACE FUNCTION accounts_fed_bump() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
  -- 新增：无条件取号。
  IF TG_OP = 'INSERT' THEN
    NEW.fed_seq := nextval('accounts_fed_seq');
    RETURN NEW;
  END IF;

  -- 显式写了 fed_seq（联邦复制落库、或上面的补号）→ 尊重来源，不改号。
  -- 只有「本节点自己的改动」才该在这里取号。
  IF NEW.fed_seq IS DISTINCT FROM OLD.fed_seq THEN
    RETURN NEW;
  END IF;

  -- 只动了 last_seen_at：不算目录变更。每次心跳都涨号的话，
  -- 每个对端每分钟都会以为「有变化」而跑一轮，白白烧隧道流量。
  IF (to_jsonb(NEW) - 'last_seen_at' - 'fed_seq')
     IS NOT DISTINCT FROM (to_jsonb(OLD) - 'last_seen_at' - 'fed_seq') THEN
    RETURN NEW;
  END IF;

  NEW.fed_seq := nextval('accounts_fed_seq');
  RETURN NEW;
END $$;

DROP TRIGGER IF EXISTS accounts_fed_bump_trg ON accounts;
CREATE TRIGGER accounts_fed_bump_trg
  BEFORE INSERT OR UPDATE ON accounts
  FOR EACH ROW EXECUTE FUNCTION accounts_fed_bump();

-- 目录查询固定是「本节点自己的账号 + fed_seq > 游标 + 按 fed_seq 升序」。
-- 复合索引按这个顺序建，增量拉取就是一次范围扫描，不必排序。
CREATE INDEX IF NOT EXISTS accounts_home_node_fed_seq_idx
  ON accounts (home_node, fed_seq);

-- 摘要查询要扫「本节点自己的全部账号」，给 home_node 单列一个（部分索引更小）。
CREATE INDEX IF NOT EXISTS accounts_home_node_idx
  ON accounts (home_node);

-- ── B. 对端同步进度 ──
-- 只存「进度」，不存节点身份：节点是谁、地址、公钥一律以已签名清单为准。
-- 两份真相会打架 —— 清单说 rev 5 有 n1，表里还留着 rev 3 的 n1 旧地址，
-- 出问题时没人说得清该信哪个。
CREATE TABLE IF NOT EXISTS federation_peers (
  -- 对端的节点号（1..1023）。0 是自己，不可能出现在这里。
  node_id       SMALLINT    PRIMARY KEY CHECK (node_id BETWEEN 1 AND 1023),
  -- 已成功拉到的最大 fed_seq。0 = 还没拉过（首轮走全量）。
  cursor        BIGINT      NOT NULL DEFAULT 0,
  -- 上一轮对端报的摘要。用于发现「游标到顶但内容变了」的漂移（触发器漏跑、有人直接改库）。
  digest        TEXT        NOT NULL DEFAULT '',
  last_sync_at  TIMESTAMPTZ,
  -- 最近一次失败原因（只存一行，够判断「是不是一直在同一处炸」）。
  last_error    TEXT        NOT NULL DEFAULT '',
  fail_count    INT         NOT NULL DEFAULT 0,
  created_at    TIMESTAMPTZ NOT NULL DEFAULT now(),
  updated_at    TIMESTAMPTZ NOT NULL DEFAULT now()
);
