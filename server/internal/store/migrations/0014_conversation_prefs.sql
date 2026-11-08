-- 0014：会话偏好（用户侧置顶 / 免打扰）。
--
-- 注意与 mutes 表的区别，这两件事以前容易被混为一谈：
--   mutes              = **管理员**禁言，限制你发消息，是治理手段；
--   conversation_prefs = **你自己**的阅读偏好，只影响你自己看到的排序与角标，不限制任何人。
--
-- 用一张 (account_id, conversation_key) 的表而不是给 messages 加列：
-- 偏好属于「人 × 会话」，与会话里有多少条消息无关；一个会话两个用户可以有不同偏好。
--
-- muted 是布尔而不是到期时间：微信的「消息免打扰」没有期限概念，
-- 加一个 muted_until 只会带来「到期了要不要写定时任务」的无谓复杂度
-- （本项目一贯用判定式而非定时任务，见 mutes 的到期判定）。
--
-- 回滚：旧代码不读这张表，回滚后置顶与免打扰设置会被忽略（数据保留）。

CREATE TABLE IF NOT EXISTS conversation_prefs (
  account_id       BIGINT NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
  conversation_key TEXT   NOT NULL,
  -- NULL = 未置顶；有值 = 置顶时刻（同时用做置顶区内的排序依据）
  pinned_at        TIMESTAMPTZ,
  muted            BOOLEAN NOT NULL DEFAULT FALSE,
  updated_at       TIMESTAMPTZ NOT NULL DEFAULT now(),
  PRIMARY KEY (account_id, conversation_key),
  -- 与 httpapi 层 64 字符的上限保持一致，防止绕过接口写脏数据
  CONSTRAINT conversation_prefs_key_len_check CHECK (char_length(conversation_key) BETWEEN 1 AND 64)
);

-- 会话列表按「置顶优先」排序时需要只取有偏好的行，小表但加索引零成本。
CREATE INDEX IF NOT EXISTS conversation_prefs_account_idx
  ON conversation_prefs (account_id);
