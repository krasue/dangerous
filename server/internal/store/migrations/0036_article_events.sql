-- ═══════════════════ 0036_article_events.sql · v0.38.0 ═══════════════════
-- 公众号的评论与点赞：从「没有」到「全网各存一份」。
--
-- 用户的原话是「连朋友圈评论，公众号评论点赞等都要同步。所有都要感觉像一个服务器」。
-- 改造前的实情分两半，写在这里免得以后被当成同一件事：
--   · 朋友圈：三类事件（动态 / 评论 / 点赞）已经全部走 0035 的共享序列，
--     对端能拉到 —— 缺的只是「推一把」，分钟级的轮询不算「像一个服务器」。
--   · 公众号：**根本没有评论表和点赞表**。文章是只读长文，读者只能看。
--     所以这一版不是「打通同步」，是先把这个功能建出来，再一并纳入复制。
--
-- ── 与朋友圈的结构差别，以及为什么没照抄 ──
-- 1. 朋友圈的 `moment_likes` 主键是 (moment_id, account_id)，本版照用
--    (article_id, account_id)：点赞没有代理主键，复合键就是它的身份。
-- 2. 朋友圈评论的 comment_id 前缀是 `cmt_`。这里用 **`acmt_`**：
--    两个校验器各自只看自己的前缀，混用会让「把朋友圈评论塞进文章评论」这种
--    越权写入在格式校验这一层就放过去，只剩外键那道闸。
-- 3. 事件序列**独立**（article_event_seq），不与 moment_fed_seq 混用。
--    混用会让「拉朋友圈」和「拉文章互动」共用一条游标，一方卡住另一方也停。
--
-- ── 为什么评论也参与 fed_seq 编号，而不靠「文章 updated_at」 ──
-- 文章本身有 `articles_fed_seq`，但那个序列管的是**正文**。评论是独立事件，
-- 而且条数会远超文章数；塞进同一个序列会让「改一次正文」把整段评论游标顶掉。
--
-- 本文件在事务里执行（store.go 的 applyOne），不写 BEGIN/COMMIT。

-- ── A. 评论 ──
CREATE TABLE IF NOT EXISTS article_comments (
  -- 对外 id：acmt_<unixMilli hex 12><8B 随机 hex>。与 cmt_ 分前缀，见文件头第 2 条。
  comment_id     TEXT        PRIMARY KEY,
  article_id     TEXT        NOT NULL REFERENCES articles(id) ON DELETE CASCADE,
  -- 作者注销后退化成「已注销用户」，评论本身留着 —— 删一行评论会让对话断掉。
  author_id      BIGINT      REFERENCES accounts(id) ON DELETE SET NULL,
  content_cipher BYTEA       NOT NULL,
  key_version    INT         NOT NULL DEFAULT 1,
  -- 命中敏感词的次数。正文已替换，这个计数只给管理端做统计。
  hit_count      INT         NOT NULL DEFAULT 0,
  -- 归属节点：这一行由哪台机器说了算，接收端校验它必须等于对端号。
  home_node      SMALLINT    NOT NULL DEFAULT 0 CHECK (home_node BETWEEN 0 AND 1023),
  -- 事件号（共享序列），0 表示还没编过号，触发器补。
  fed_seq        BIGINT      NOT NULL DEFAULT 0,
  -- 副本来自哪个节点；NULL = 本机自己产生的（本机是权威）。
  origin_node    SMALLINT,
  created_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
  -- 软删：删掉的评论继续占着事件号，对端才知道「这条没了」。
  deleted_at     TIMESTAMPTZ
);

-- 详情页的主查询：某篇文章的评论，按时间正序。
CREATE INDEX IF NOT EXISTS article_comments_article_idx
  ON article_comments (article_id, created_at) WHERE deleted_at IS NULL;

-- 对端增量拉取：只扫本机权威的行。
CREATE INDEX IF NOT EXISTS article_comments_origin_fed_idx
  ON article_comments (fed_seq) WHERE origin_node IS NULL;

-- ── B. 点赞 ──
-- 🔴 取消赞留墓碑（removed_at），不 DELETE。理由与 0035 的 moment_likes 完全一样：
--    硬删的行从表里消失，游标式增量同步永远学不到「他取消了」，
--    对端会一直显示那个赞，而两边都不报错。
CREATE TABLE IF NOT EXISTS article_likes (
  article_id  TEXT        NOT NULL REFERENCES articles(id) ON DELETE CASCADE,
  account_id  BIGINT      NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
  home_node   SMALLINT    NOT NULL DEFAULT 0 CHECK (home_node BETWEEN 0 AND 1023),
  fed_seq     BIGINT      NOT NULL DEFAULT 0,
  origin_node SMALLINT,
  removed_at  TIMESTAMPTZ,
  created_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
  PRIMARY KEY (article_id, account_id)
);

CREATE INDEX IF NOT EXISTS article_likes_active_idx
  ON article_likes (article_id) WHERE removed_at IS NULL;

CREATE INDEX IF NOT EXISTS article_likes_origin_fed_idx
  ON article_likes (fed_seq) WHERE origin_node IS NULL;

-- ── C. 共享事件序号 + 触发器 ──
-- 一张表一条事件：评论与点赞由两个不同操作产生，却要在对端按**发生顺序**重放
-- （评论的外键挂在 articles 上，点赞也是）。一个共享序列让 fed_seq 成为
-- 全局单调的事件号，一条游标就能按序穿起两类事件 —— 与 0035 同一套理由。
CREATE SEQUENCE IF NOT EXISTS article_event_seq;

CREATE OR REPLACE FUNCTION article_event_bump() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
  IF TG_OP = 'INSERT' THEN
    -- 副本自带号（联邦落地）→ 尊重来源。
    -- 🔴 少了这一句，对端的游标会被本机的号打乱，表现为「这台机器永远在重拉同一批事件」。
    IF NEW.fed_seq <> 0 THEN
      RETURN NEW;
    END IF;
    NEW.fed_seq := nextval('article_event_seq');
    RETURN NEW;
  END IF;

  -- 显式改号（联邦落地 / 手工修数据）→ 原样放行。
  IF NEW.fed_seq IS DISTINCT FROM OLD.fed_seq THEN
    RETURN NEW;
  END IF;

  -- 整行没变 → 不涨号。
  IF (to_jsonb(NEW) - 'fed_seq') IS NOT DISTINCT FROM (to_jsonb(OLD) - 'fed_seq') THEN
    RETURN NEW;
  END IF;

  NEW.fed_seq := nextval('article_event_seq');
  RETURN NEW;
END $$;

DROP TRIGGER IF EXISTS article_comments_fed_bump_trg ON article_comments;
CREATE TRIGGER article_comments_fed_bump_trg
  BEFORE INSERT OR UPDATE ON article_comments
  FOR EACH ROW EXECUTE FUNCTION article_event_bump();

DROP TRIGGER IF EXISTS article_likes_fed_bump_trg ON article_likes;
CREATE TRIGGER article_likes_fed_bump_trg
  BEFORE INSERT OR UPDATE ON article_likes
  FOR EACH ROW EXECUTE FUNCTION article_event_bump();

-- ── D. 对端的文章互动同步进度 ──
-- 与 article_cursor（正文）分开存：正文同步炸了不该把评论一起卡住，反之亦然。
ALTER TABLE federation_peers ADD COLUMN IF NOT EXISTS article_event_cursor BIGINT NOT NULL DEFAULT 0;
ALTER TABLE federation_peers ADD COLUMN IF NOT EXISTS article_event_digest TEXT   NOT NULL DEFAULT '';

-- 🔴 本版**不新增** admin_audit 动作：写评论/点赞是普通用户行为，删评论走
--    「作者或管理员」判定但不需要审计留痕（与朋友圈评论一致）。
--    admin_audit_action_check 保持 0033 的 36 个值不动。
