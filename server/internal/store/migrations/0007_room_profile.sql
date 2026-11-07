-- 0007：聊天群资料与容量。
--
-- 起因（用户 2026-11-07）：
--   1) 「建房」这个叫法要改成「聊天群」，并且成员上限要 2000 人（原 CHECK 卡在 200）；
--   2) 群要有自己的头像和群说明，成员进群能看明白这是什么群。
--
-- 回滚：本迁移只加列 / 放宽 CHECK / 新建空表，回滚代码后旧版本仍可正常读写
--       （旧代码不读新列，max_members 变小只会让已超员的旧群无法再加人）。

-- ── A. 容量：2–2000 ───────────────────────────────────────
ALTER TABLE rooms DROP CONSTRAINT IF EXISTS rooms_max_members_check;
-- 已有群一并放宽到 2000：新上限是「能力」不是「承诺」，旧群按老数字显示会显得莫名。
UPDATE rooms SET max_members = 2000 WHERE max_members < 2000;
ALTER TABLE rooms ALTER COLUMN max_members SET DEFAULT 2000;
ALTER TABLE rooms ADD CONSTRAINT rooms_max_members_check
  CHECK (max_members BETWEEN 2 AND 2000);

-- ── B. 群资料 ─────────────────────────────────────────────
ALTER TABLE rooms
  ADD COLUMN IF NOT EXISTS avatar_object TEXT NOT NULL DEFAULT '',  -- 对象键（rooms/<id>/<key>.jpg），不存 URL
  ADD COLUMN IF NOT EXISTS description   TEXT NOT NULL DEFAULT '';

ALTER TABLE rooms DROP CONSTRAINT IF EXISTS rooms_description_len_check;
ALTER TABLE rooms ADD CONSTRAINT rooms_description_len_check
  CHECK (char_length(description) <= 200);

-- ── C. 群头像（结构与 avatars 对齐，独立表避免 account_id NOT NULL 的语义污染）──
CREATE TABLE IF NOT EXISTS room_avatars (
  object_key TEXT PRIMARY KEY,                       -- rooms/<room_id>/<object_key>，明文 JPEG
  room_id    BIGINT NOT NULL REFERENCES rooms(id) ON DELETE CASCADE,
  width      INTEGER NOT NULL, height INTEGER NOT NULL,
  byte_size  INTEGER NOT NULL, mime TEXT NOT NULL DEFAULT 'image/jpeg',
  sha256     BYTEA   NOT NULL, created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS room_avatars_room_idx ON room_avatars (room_id, created_at DESC);
