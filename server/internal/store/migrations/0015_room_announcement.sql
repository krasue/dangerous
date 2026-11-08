-- 0015：群公告。
--
-- 与既有 rooms.description（群说明，≤200 字，v0.9.0）的分工：
--   description  = 这个群是干什么的（长期不变，加入前就能看到）
--   announcement = 最近要通知大家的一件事（会变，群主/管理员可改）
--
-- 上限 500 字：公告常带时间地点与注意事项，200 字不够用；
-- 但也别放宽到无限 —— 它会出现在每个成员的聊天页顶部。
--
-- 回滚：旧代码不读这两列，回滚后公告不再显示，数据保留。

ALTER TABLE rooms
  ADD COLUMN IF NOT EXISTS announcement TEXT NOT NULL DEFAULT '',
  ADD COLUMN IF NOT EXISTS announcement_updated_at TIMESTAMPTZ;

ALTER TABLE rooms DROP CONSTRAINT IF EXISTS rooms_announcement_len_check;
ALTER TABLE rooms ADD CONSTRAINT rooms_announcement_len_check
  CHECK (char_length(announcement) <= 500);
