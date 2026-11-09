-- 0028：让注销的账号把用户名还回来（v0.26.0 / P4）
--
-- 问题（真跑才暴露）：
--   realm 内用户名唯一，而 0021 建的 accounts_realm_username_uq 没有部分条件，
--   于是**墓碑也占着用户名**。一条链路就此死锁：
--
--     n0 硬删 alice → n1 的副本被对账降级成墓碑（仍占名）
--     → 同一个人在 n0 重新注册 alice（新 id）
--     → n1 插入撞用户名 → 冲突跳过 → 他在 n1 上永远登不上，
--       而 n1 那条墓碑的密码哈希还是旧口令 —— 旧密码还能用，安全上更糟。
--
--   0021 之后 dropStaleTombstone() 一直在替这段逻辑擦屁股（删掉占名墓碑再重试），
--   但那是「删别人一条历史」换「能写进去一行」，方向是错的。
--
-- 做法：把唯一性收敛到「活着的账号」。
--   deleted_at IS NULL 的行仍然 (home_realm, username_norm) 唯一 —— 这一条不能松，
--   松了就等于允许两个活人同名，登录靠 ORDER BY 去赌。
--   墓碑不参与唯一性，因此可以被同名的新账号共存；墓碑行本身保留，
--   它的 id 还被消息、好友关系、审计引用着，删不得。
--
-- ⚠️ 配套改动不可省（本版一起做的）：
--   getAccountByNorm 的 ORDER BY 必须变成「未删除优先」再「本域优先」。
--   索引放开之后库里会真的出现同名两行（一墓碑一活口），
--   旧排序按 id 定序，很可能选中墓碑 → 「刚注册完却登不进去」。
--
-- ⚠️ 上线顺序：本迁移与带新排序的服务端必须同批部署。老服务端配新索引，
--   在「同名墓碑 + 新注册」的场景下会偶发登不进（窗口很短，但不为零）。

DROP INDEX IF EXISTS accounts_realm_username_uq;

CREATE UNIQUE INDEX IF NOT EXISTS accounts_realm_username_uq
  ON accounts (home_realm, username_norm)
  WHERE deleted_at IS NULL;

-- 不再另建 (username_norm) WHERE deleted_at IS NULL：0022 的
-- accounts_username_norm_lookup_idx 已经能服务 `username_norm = $1` 的等值查找，
-- 多一个索引只是给每次写入加负担。放开唯一性后真正变的是「可能返回两行」，
-- 那是 ORDER BY 的问题，不是索引的问题。
