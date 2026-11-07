-- 0006：词条分类改为「自由标签」。
--
-- 背景：0004 把 category 锁死成 7 个英文枚举（abuse/ad_solicit/.../custom），
-- 而管理后台表单默认填的是中文分类 → 新建词条必然被 CHECK 拒绝，
-- 表现为「词条不合法」。分类只是后台分组标签，不承担内容合法性判定，
-- 任何词条都应当可以入库，故只保留「非空 + 长度」这一层弱约束。
--
-- 回滚：见 releases/<版本>/ROLLBACK 说明；本迁移只放宽约束，不回写数据。

ALTER TABLE sensitive_words DROP CONSTRAINT IF EXISTS sensitive_words_category_check;
ALTER TABLE sensitive_words DROP CONSTRAINT IF EXISTS sensitive_words_category_len_check;

-- btrim 后非空：全空白分类没有分组意义；32 字符足够覆盖中文分类名。
ALTER TABLE sensitive_words ADD CONSTRAINT sensitive_words_category_len_check
  CHECK (btrim(category) <> '' AND char_length(category) <= 32);

-- 0004 建的索引按 category 过滤预置词，约束放宽后索引仍然有效，无需重建。
COMMENT ON COLUMN sensitive_words.category IS
  '管理员自由分类标签（如「辱骂」「政治」）；预设词沿用英文枚举键，仅作分组，不参与匹配逻辑';
