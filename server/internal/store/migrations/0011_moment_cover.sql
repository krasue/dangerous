-- 0011_moment_cover.sql —— 朋友圈封面图（v0.11.0）
--
-- 朋友圈顶部的封面照片：与头像同为「明文 JPEG 存对象存储」，不经过 MessageCipher
-- （封面是主页装饰，不是聊天内容；加密反而让 nginx/浏览器都无法缓存）。
--
-- 只存对象键，磁盘路径由 account_id + 键派生（covers/<account_id>/<key>.jpg），
-- 与 avatars 的约定一致。不复用 avatars 表：封面是宽图、没有 128/64 缩放档，
-- 且头像表的主键语义是「一张头像一条」，混进封面会让头像清理逻辑误删。

ALTER TABLE accounts ADD COLUMN IF NOT EXISTS cover_object TEXT;

-- 唯一索引一身二用：
--   1. 保证同一对象键不会同时挂在两个账号上（GET /covers/{key} 要反查归属，
--      若键可重复，反查就会随机取到一个账号的磁盘路径，等于让 A 读到 B 的封面）；
--   2. 给这条反查加索引，避免全表扫。NULL 不参与唯一性。
CREATE UNIQUE INDEX IF NOT EXISTS accounts_cover_object_uq
    ON accounts (cover_object) WHERE cover_object IS NOT NULL;
