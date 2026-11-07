-- ═══════════════════ 0010_moments.sql · v0.10.0 ═══════════════════
-- 朋友圈（moments）。只新增，不改写 0001–0009；幂等，可在已有数据上重复执行。
--
-- 设计要点：
--   1. 正文与评论一律存密文（content_cipher），复用 messages 的 MessageCipher /
--      key_version 语义，落库前先做敏感词替换 —— DB dump 搜不到明文。
--   2. 图片复用 image_blobs（同一套加密对象 + TTL 清理），本表只存 blob_id 引用，
--      因此不加外键（blob 过期清理不应连带删动态，与 messages.blob_id 一致）。
--   3. 可见范围只有两档：friends（好友可见，默认）/ private（仅自己）。
--      不做分组可见 —— 好友关系只有「是 / 不是」，多一档就多一套越权边界。
--   4. moment_id 是对外字符串 ID（crypto.NewMomentID），与 messages.message_id 同风格，
--      避免自增 ID 被枚举用来遍历他人动态。

CREATE TABLE IF NOT EXISTS moments (
  id             BIGSERIAL PRIMARY KEY,
  moment_id      TEXT NOT NULL UNIQUE,
  author_id      BIGINT NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
  content_cipher BYTEA  NOT NULL,                       -- [ver:1][nonce:12][GCM(替换后文本)]
  key_version    SMALLINT NOT NULL DEFAULT 1,
  hit_count      SMALLINT NOT NULL DEFAULT 0,           -- 仅元数据，绝无原文
  visibility     TEXT NOT NULL DEFAULT 'friends'
                 CHECK (visibility IN ('friends','private')),
  created_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
  deleted_at     TIMESTAMPTZ
);
-- 时间线主查询：按 id 倒序游标翻页。部分索引避开软删行。
CREATE INDEX IF NOT EXISTS moments_author_idx
  ON moments (author_id, id DESC) WHERE deleted_at IS NULL;
CREATE INDEX IF NOT EXISTS moments_timeline_idx
  ON moments (id DESC) WHERE deleted_at IS NULL;

CREATE TABLE IF NOT EXISTS moment_images (
  moment_id TEXT    NOT NULL REFERENCES moments(moment_id) ON DELETE CASCADE,
  blob_id   TEXT    NOT NULL,
  position  SMALLINT NOT NULL DEFAULT 0,                -- 0 起，决定九宫格顺序
  PRIMARY KEY (moment_id, position)
);
-- 下载鉴权反查：给定 blob_id 找它出现在哪些动态里。
CREATE INDEX IF NOT EXISTS moment_images_blob_idx ON moment_images (blob_id);

CREATE TABLE IF NOT EXISTS moment_likes (
  moment_id  TEXT   NOT NULL REFERENCES moments(moment_id) ON DELETE CASCADE,
  account_id BIGINT NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
  created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  PRIMARY KEY (moment_id, account_id)
);
CREATE INDEX IF NOT EXISTS moment_likes_account_idx ON moment_likes (account_id, created_at DESC);

CREATE TABLE IF NOT EXISTS moment_comments (
  id             BIGSERIAL PRIMARY KEY,
  comment_id     TEXT   NOT NULL UNIQUE,                -- 对外 ID，同时作为密文 AAD 的绑定锚
  moment_id      TEXT   NOT NULL REFERENCES moments(moment_id) ON DELETE CASCADE,
  author_id      BIGINT REFERENCES accounts(id) ON DELETE SET NULL,
  content_cipher BYTEA  NOT NULL,
  key_version    SMALLINT NOT NULL DEFAULT 1,
  hit_count      SMALLINT NOT NULL DEFAULT 0,
  created_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
  deleted_at     TIMESTAMPTZ
);
CREATE INDEX IF NOT EXISTS moment_comments_moment_idx
  ON moment_comments (moment_id, id) WHERE deleted_at IS NULL;
