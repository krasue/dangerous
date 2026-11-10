-- ═══════════════════ 0033_articles.sql · v0.33.0 ═══════════════════
-- P5-3 公众号：写在「危险」里、全体会员可见的长文。
--
-- 与朋友圈的关键差别，决定了下面每一个字段：
--   · 朋友圈是「给好友看的一段话」，公众号是「给所有人看的一篇文章」——
--     可见性没有 friends/private 之分，只要是会员就能读（D-P5-3）。
--   · 正文是 **Markdown 源文**，不是渲染后的 HTML。存源文才能在别的机器上
--     用同样的渲染器重排、才能以后改字号/换主题而不用重写存量文章。
--   · 文章会被人反复改。改一次算一次 fed_seq，对端拉的就是「最后的版本」，
--     不做 revision 历史 —— 留历史要连带留每个版本的密文，而产品没这个需求。
--
-- 加密：标题、摘要、正文全部密文落库（与聊天、朋友圈同一套 MessageCipher），
-- AAD 分别绑 article:<id>:title / :summary / :body。
-- 🔴 不加密的只有 status / 归属 / 时间这类**结构性字段** —— 列表页要按它们
--    排序与分页，加密了就只能全表解密再排序，一页 20 条要解 5 万篇。
--
-- 本文件在事务里执行（store.go 的 applyOne），不写 BEGIN/COMMIT。

-- ── A. 文章主表 ──
CREATE TABLE IF NOT EXISTS articles (
  -- 对外 id：art_<26 位随机串>。与 blob_id 同一套生成器。
  -- 🔴 不用 BIGSERIAL：两台机器各自发的文章必然撞号，而 id 是所有引用
  --    （article_images / 前端路由 / 对端副本）的唯一线索。随机串还能顺带
  --    让「猜 id 遍历全站」失效，虽然列表接口本来就公开。
  id              TEXT        PRIMARY KEY,
  author_id       BIGINT      NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
  -- 归属节点 = 作者归属节点 = 这篇文章的权威节点。只有它能改、能删。
  home_node       SMALLINT    NOT NULL DEFAULT 0 CHECK (home_node BETWEEN 0 AND 1023),
  title_cipher    BYTEA       NOT NULL,
  -- 摘要：作者可自定义；留空则列表页用正文首段（截断在后端做）。
  summary_cipher  BYTEA       NOT NULL DEFAULT '',
  body_cipher     BYTEA       NOT NULL,
  -- 封面图。空串 = 没有封面（列表页显示纯文字卡片）。
  cover_blob      TEXT        NOT NULL DEFAULT '',
  -- published = 已发布（全体会员可见）; draft = 草稿（只有作者自己看得见）
  -- taken_down = 被管理员下架（内容仍在，谁都读不到，作者能看到原因）
  status          TEXT        NOT NULL DEFAULT 'draft'
                              CHECK (status IN ('draft', 'published', 'taken_down')),
  word_count      INT         NOT NULL DEFAULT 0 CHECK (word_count >= 0),
  view_count      BIGINT      NOT NULL DEFAULT 0 CHECK (view_count >= 0),
  -- 发布时刻 *与* 创建时刻分开：草稿放一年才发，列表里不该显示一年前的日期。
  published_at    TIMESTAMPTZ,
  taken_down_at   TIMESTAMPTZ,
  taken_down_by   BIGINT      REFERENCES accounts(id) ON DELETE SET NULL,
  -- 删除用软删：文章里的图片 blob 还在，硬删会留下永远访问不到的死对象。
  deleted_at      TIMESTAMPTZ,
  -- 联邦增量游标（见下面 C 段）
  fed_seq         BIGINT      NOT NULL DEFAULT 0,
  origin_node     SMALLINT,
  created_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
  updated_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
  -- 正文上限 20 万字：够写一本书的一章，又不至于让一条 JSON 撑爆内存。
  CONSTRAINT articles_body_len_check CHECK (octet_length(body_cipher) <= 800000)
);

-- 列表页的主查询：published → 按 published_at 倒序翻页。
-- 部分索引：草稿和被下架的文章永远不进列表，不该占索引空间。
CREATE INDEX IF NOT EXISTS articles_feed_idx
  ON articles (published_at DESC, id DESC)
  WHERE deleted_at IS NULL AND status = 'published';

-- 「我写的」列表：草稿 + 已发布 + 被下架都要显示，所以不带 status 过滤。
CREATE INDEX IF NOT EXISTS articles_author_idx
  ON articles (author_id, created_at DESC)
  WHERE deleted_at IS NULL;

-- 对端增量拉取：home_node + fed_seq 升序。
CREATE INDEX IF NOT EXISTS articles_home_node_fed_seq_idx
  ON articles (home_node, fed_seq);

-- ── B. 文章内的图片 ──
-- 与 moment_images 同构：一行 = 一张图，position 保住正文里的出现顺序
-- （正文里的引用是 ![](/api/v1/images/<blob_id>)，顺序用于封面兜底）。
CREATE TABLE IF NOT EXISTS article_images (
  id         BIGSERIAL   PRIMARY KEY,
  article_id TEXT        NOT NULL REFERENCES articles(id) ON DELETE CASCADE,
  blob_id    TEXT        NOT NULL,
  position   INT         NOT NULL DEFAULT 0,
  UNIQUE (article_id, blob_id)
);

CREATE INDEX IF NOT EXISTS article_images_blob_idx ON article_images (blob_id);

-- ── C. 变更序号（对端按它增量拉取）──
-- 与 accounts.fed_seq / rooms.fed_seq 同款：触发器件维护，任何内容改动都涨号。
-- 🔴 复制落库时必须尊重对端带来的 fed_seq（走 INSERT ... ON CONFLICT 时
--    也走 INSERT 分支），否则对端的游标会被本机的号打乱，表现为
--    「这台机器永远在重拉同一批文章」。
CREATE SEQUENCE IF NOT EXISTS articles_fed_seq;

CREATE OR REPLACE FUNCTION articles_fed_bump() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
  IF TG_OP = 'INSERT' THEN
    IF NEW.fed_seq <> 0 THEN
      RETURN NEW;
    END IF;
    NEW.fed_seq := nextval('articles_fed_seq');
    RETURN NEW;
  END IF;

  -- 显式改号（联邦落地 / 手工修数据）→ 尊重来源。
  IF NEW.fed_seq IS DISTINCT FROM OLD.fed_seq THEN
    RETURN NEW;
  END IF;

  -- 只涨浏览数（或整行没变）不算内容变更。否则每有人读一次，所有节点都要
  -- 重拉一遍这篇文章，而 view_count 是**本地计数**，本来就不该跨节点对齐
  -- （各机各算，读的人在哪就在哪加一）。这是本表唯一「允许两机不一致」的列，
  -- 写在这里免得以后有人把它当成 bug 去"修"。
  IF (to_jsonb(NEW) - 'view_count' - 'fed_seq' - 'updated_at')
     IS NOT DISTINCT FROM (to_jsonb(OLD) - 'view_count' - 'fed_seq' - 'updated_at') THEN
    RETURN NEW;
  END IF;

  NEW.fed_seq := nextval('articles_fed_seq');
  NEW.updated_at := now();
  RETURN NEW;
END $$;

DROP TRIGGER IF EXISTS articles_fed_bump_trg ON articles;
CREATE TRIGGER articles_fed_bump_trg
  BEFORE INSERT OR UPDATE ON articles
  FOR EACH ROW EXECUTE FUNCTION articles_fed_bump();

-- ── D. 对端的文章同步进度 ──
-- 与 room_cursor / room_digest 分开存：文章同步炸了不该把群目录一起卡住。
ALTER TABLE federation_peers ADD COLUMN IF NOT EXISTS article_cursor BIGINT NOT NULL DEFAULT 0;
ALTER TABLE federation_peers ADD COLUMN IF NOT EXISTS article_digest TEXT   NOT NULL DEFAULT '';

-- ── E. 审计动作白名单 ──
-- 🔴 这是本项目最贵的坑（0004 建、0016/0020/0021/0032 各扩一次）：
--    新增任何 InsertAudit 的动作名都必须同步加进来，否则 23514 →
--    事务内整体回滚 → 接口 500 且什么都没做。
--    其余值逐字保留，一个都不能漏。
ALTER TABLE admin_audit DROP CONSTRAINT IF EXISTS admin_audit_action_check;
ALTER TABLE admin_audit ADD CONSTRAINT admin_audit_action_check CHECK (action IN (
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
  'node_add','node_update','node_remove','node_revoke',
  'manifest_publish','manifest_reject',
  'federation_peer_add','federation_peer_remove',
  'federation_force_sync','federation_replay_event',
  'ticket_revoke','node_drain',
  'node_demote_admins','message_backfill',
  -- v0.33.0（公众号）
  'article_takedown','article_restore'
));
