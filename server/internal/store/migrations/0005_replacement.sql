-- ═════════════════════ 0005_replacement.sql · 修复 v0.8.0 缺列 ═══════════════════
-- 补齐 sensitive_words.replacement（replace 类型的目标替换串；reject 类型留空）。
-- 幂等、向后兼容 v0.8.0 已有数据：NOT NULL 列带常量默认值 ''，PG 11+ 在线添加不重写表。
-- 仅新增列，不改写 0001–0004，无破坏性改列（见 ROLLBACK.md 数据层约束）。

ALTER TABLE sensitive_words
  ADD COLUMN IF NOT EXISTS replacement TEXT NOT NULL DEFAULT '';
