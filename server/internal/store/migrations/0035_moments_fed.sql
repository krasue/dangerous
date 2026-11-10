-- ═══════════════════ 0035_moments_fed.sql · v0.35.0 ═══════════════════
-- P5-4 收尾：朋友圈跨节点全量复制。
--
-- 用户的原话是「一台服务器挂掉，资料一个字都不能丢」。v0.34.0 已经让
-- 私聊、头像、封面、图片字节全网各存一份，唯独朋友圈四张表一条都不过去 ——
-- 那台机器一挂，所有动态、评论、点赞就只剩一份。这个文件补上这一块。
--
-- ── 为什么三张表共用一个序号序列 ──
-- 朋友圈的「一件事」有三种形态：发动态、写评论、点赞。它们由三个不同的
-- 操作产生，却要在对端按**发生顺序**重放（评论必须晚于它所属的动态，
-- 否则外键直接 23503）。三个独立序列会给出三条互不可比的游标，
-- 翻页时无法判断「下一个事件落在哪张表里」；一个共享序列则让
-- `fed_seq` 成为全局单调的事件号，一条游标就能按序穿起全部三类事件。
--
-- ── 为什么保留 origin_node 而不是只看 fed_seq ──
-- fed_seq 来自各机自己的序列，n0 的 100 与 n1 的 100 毫无关系。
-- 因此「谁说了算」不能比大小，只能看归属：
--   · origin_node IS NULL  → 这一行是本机产生的，本机是它的权威；
--   · origin_node = 别的节点 → 这是副本，只有来源节点的更新能覆盖它。
-- 这条规则让「本地人自己发的动态」永远不会被一个旧副本改回去。
--
-- 本文件在事务里执行（store.go 的 applyOne），不写 BEGIN/COMMIT。

-- ── A. 共享事件序号 ──
CREATE SEQUENCE IF NOT EXISTS moment_fed_seq;

-- ── B. 三张表补齐联邦字段 ──
-- home_node：这一行的**归属节点**（谁有权改它）。接收端校验它必须等于
--            对端的节点号，挡住「A 节点替 B 节点发动态」这类越权。
-- fed_seq  ：事件号，0 表示「还没编过号」，触发器会补。
-- origin_node：副本来自哪个节点；NULL = 本机自己产生的。
ALTER TABLE moments ADD COLUMN IF NOT EXISTS home_node   SMALLINT NOT NULL DEFAULT 0;
ALTER TABLE moments ADD COLUMN IF NOT EXISTS fed_seq     BIGINT   NOT NULL DEFAULT 0;
ALTER TABLE moments ADD COLUMN IF NOT EXISTS origin_node SMALLINT;

ALTER TABLE moment_comments ADD COLUMN IF NOT EXISTS home_node   SMALLINT NOT NULL DEFAULT 0;
ALTER TABLE moment_comments ADD COLUMN IF NOT EXISTS fed_seq     BIGINT   NOT NULL DEFAULT 0;
ALTER TABLE moment_comments ADD COLUMN IF NOT EXISTS origin_node SMALLINT;

ALTER TABLE moment_likes ADD COLUMN IF NOT EXISTS home_node   SMALLINT NOT NULL DEFAULT 0;
ALTER TABLE moment_likes ADD COLUMN IF NOT EXISTS fed_seq     BIGINT   NOT NULL DEFAULT 0;
ALTER TABLE moment_likes ADD COLUMN IF NOT EXISTS origin_node SMALLINT;

-- ── C. 取消赞也留痕 ──
-- 🔴 这是朋友圈与公众号最大的结构差别：公众号是软删，朋友圈的点赞原来是
--    **硬删**（`DELETE FROM moment_likes`）。硬删的行从表里消失，游标式同步
--    永远学不到「他取消赞了」——按增量拉的对端会一直显示那个赞，
--    而任何一方都不会报错。改为留下墓碑行（removed_at 非空），
--    读取路径过滤掉即可，行本身继续参与 fed_seq 编号。
ALTER TABLE moment_likes ADD COLUMN IF NOT EXISTS removed_at TIMESTAMPTZ;

-- 读取路径的新主索引：只扫「还有效」的赞。
CREATE INDEX IF NOT EXISTS moment_likes_active_idx
  ON moment_likes (moment_id) WHERE removed_at IS NULL;

-- ── D. 给存量数据补号 ──
-- 顺序很重要：动态 → 评论 → 点赞。评论与点赞都靠外键挂在动态上，
-- 对端按 fed_seq 升序重放时父行必须已经在本地。
-- 用子查询把 nextval 的求值顺序钉在 id 上（直接 UPDATE 不保证顺序）；
-- 点赞没有 id，按 created_at 再按两个键兜底，保证可重复。
UPDATE moments m SET fed_seq = s.seq
  FROM (SELECT id, nextval('moment_fed_seq') AS seq
          FROM moments WHERE fed_seq = 0 ORDER BY id) s
 WHERE m.id = s.id;

UPDATE moment_comments c SET fed_seq = s.seq
  FROM (SELECT id, nextval('moment_fed_seq') AS seq
          FROM moment_comments WHERE fed_seq = 0 ORDER BY id) s
 WHERE c.id = s.id;

UPDATE moment_likes l SET fed_seq = s.seq
  FROM (SELECT moment_id, account_id, nextval('moment_fed_seq') AS seq
          FROM moment_likes WHERE fed_seq = 0
         ORDER BY created_at, moment_id, account_id) s
 WHERE l.moment_id = s.moment_id AND l.account_id = s.account_id;

-- ── E. 一个触发器函数，三张表共用 ──
-- 与 articles_fed_bump 同款，但少了 view_count 那一档：朋友圈三张表
-- 都没有「读了就变」的计数列，任何字段变化都是真变化，一律涨号。
CREATE OR REPLACE FUNCTION moment_fed_bump() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
  IF TG_OP = 'INSERT' THEN
    -- 副本自带号（联邦落地）→ 尊重来源，别用本机的号打乱对端游标。
    IF NEW.fed_seq <> 0 THEN
      RETURN NEW;
    END IF;
    NEW.fed_seq := nextval('moment_fed_seq');
    RETURN NEW;
  END IF;

  -- 显式改号（联邦落地 / 手工修数据）→ 原样放行。
  IF NEW.fed_seq IS DISTINCT FROM OLD.fed_seq THEN
    RETURN NEW;
  END IF;

  -- 整行没变（同一 UPDATE 重复执行）→ 不涨号，避免每条记录都被当成新事件。
  IF (to_jsonb(NEW) - 'fed_seq') IS NOT DISTINCT FROM (to_jsonb(OLD) - 'fed_seq') THEN
    RETURN NEW;
  END IF;

  NEW.fed_seq := nextval('moment_fed_seq');
  RETURN NEW;
END $$;

DROP TRIGGER IF EXISTS moments_fed_bump_trg ON moments;
CREATE TRIGGER moments_fed_bump_trg
  BEFORE INSERT OR UPDATE ON moments
  FOR EACH ROW EXECUTE FUNCTION moment_fed_bump();

DROP TRIGGER IF EXISTS moment_comments_fed_bump_trg ON moment_comments;
CREATE TRIGGER moment_comments_fed_bump_trg
  BEFORE INSERT OR UPDATE ON moment_comments
  FOR EACH ROW EXECUTE FUNCTION moment_fed_bump();

DROP TRIGGER IF EXISTS moment_likes_fed_bump_trg ON moment_likes;
CREATE TRIGGER moment_likes_fed_bump_trg
  BEFORE INSERT OR UPDATE ON moment_likes
  FOR EACH ROW EXECUTE FUNCTION moment_fed_bump();

-- 对端的增量拉取：只扫本机权威的行。
CREATE INDEX IF NOT EXISTS moments_origin_fed_idx
  ON moments (fed_seq) WHERE origin_node IS NULL;
CREATE INDEX IF NOT EXISTS moment_comments_origin_fed_idx
  ON moment_comments (fed_seq) WHERE origin_node IS NULL;
CREATE INDEX IF NOT EXISTS moment_likes_origin_fed_idx
  ON moment_likes (fed_seq) WHERE origin_node IS NULL;

-- ── F. 对端的朋友圈同步进度 ──
-- 依旧与目录 / 房间 / 文章三个游标分开存：朋友圈同步炸了不该让人登录不了。
ALTER TABLE federation_peers ADD COLUMN IF NOT EXISTS moment_cursor BIGINT NOT NULL DEFAULT 0;
ALTER TABLE federation_peers ADD COLUMN IF NOT EXISTS moment_digest TEXT   NOT NULL DEFAULT '';

-- 🔴 本版**不新增** admin_audit 动作：复制是后台行为，不是管理员操作。
--    因此 admin_audit_action_check 保持 0033 的 36 个值不动 ——
--    顺手在这里再写一遍是为了提醒后来者：不要以为「加了一版就要扩白名单」。
