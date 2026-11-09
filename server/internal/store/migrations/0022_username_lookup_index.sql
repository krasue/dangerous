-- ═══════════════════ 0022_username_lookup_index.sql · v0.22.1 ═══════════════════
-- 补一个「按用户名查」的索引。
--
-- 为什么需要（v0.22.0 在 Pi 上用 EXPLAIN 实测发现）：
--   0021 把唯一性从 accounts(username_norm) 改成 accounts(home_realm, username_norm)，
--   于是登录 / 注册查重 / 机器人重名归类这些「只按 username_norm 查」的语句
--   再也用不上那个复合索引（home_realm 是前导列，缺了它就退化成全索引扫描）。
--   实测计划从 Index Scan 变成 Seq Scan on accounts —— 现在只有 8 个账号当然无感，
--   等到几千个账号时，每次登录都要扫全表，而且这类退化不会报错、只会越来越慢。
--
-- 为什么用 text_pattern_ops：
--   同一个索引要同时服务两种查法 ——
--     · 等值：WHERE username_norm = $1   （登录、注册查重、机器人冲突归类）
--     · 前缀：WHERE username_norm LIKE 'abc%'  （用户搜索的账号通道）
--   默认操作符类在非 C collation 下无法为 LIKE 前缀做范围扫描，text_pattern_ops 可以，
--   而且它同样支持等值比较。一个索引顶两个用，不必再建一条。
--
-- 本文件在事务里执行（store.go 的 applyOne），因此不写 BEGIN/COMMIT。
-- 幂等：IF NOT EXISTS，重复启动不会报错。

CREATE INDEX IF NOT EXISTS accounts_username_norm_lookup_idx
  ON accounts (username_norm text_pattern_ops);
