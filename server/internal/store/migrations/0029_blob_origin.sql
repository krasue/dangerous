-- 0029_blob_origin.sql —— 图片跨节点：blob 的归属节点（v0.27.0 / P4-2-2）
--
-- 问题：image_blobs 原本假设「元数据与字节在同一台机器上」。跨节点发图之后，
-- 接收节点只有元数据（width/height/mime/sha256），字节还在源节点磁盘上。
--
-- 语义（刻意用 NULL 而不是哨兵值）：
--   origin_node IS NULL  → 字节就在本机，storage_path 非空。**这是绝大多数行。**
--   origin_node NOT NULL → 字节在 origin_node 那台机器上，首次查看时才回源拉取。
--
-- 为什么不用 0 表示「本机」：0 是合法节点号（生产这台就是 n0）。这个项目里
-- 「拿 0 当哨兵」已经埋过六次 bug，所以这次直接让 NULL 承担「没有远端」的含义 ——
-- NULL 不可能是任何节点号，判起来也不会有歧义。
ALTER TABLE image_blobs ADD COLUMN IF NOT EXISTS origin_node INT;
ALTER TABLE image_blobs ADD COLUMN IF NOT EXISTS fetched_at  TIMESTAMPTZ;

COMMENT ON COLUMN image_blobs.origin_node IS
  '字节所在节点；NULL 表示字节在本机。NULL 与 0 必须区分：0 号节点是合法节点。';
COMMENT ON COLUMN image_blobs.fetched_at IS
  '回源成功的时刻。NULL 表示还没拉过（或拉过但没成功，不会写半个文件）。';

-- 回源任务只需要扫「有源节点的行」，部分索引省空间也省误命中。
CREATE INDEX IF NOT EXISTS image_blobs_origin_idx
  ON image_blobs (origin_node) WHERE origin_node IS NOT NULL;
